package desktop

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	coreprojects "github.com/Rycen7822/NeoWarp/core/projects"
	"github.com/Rycen7822/NeoWarp/core/workspace"
	wsgit "github.com/Rycen7822/NeoWarp/core/workspace/git"
	wslsp "github.com/Rycen7822/NeoWarp/core/workspace/lsp"
	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	"github.com/Rycen7822/NeoWarp/desktop/boards"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	"github.com/Rycen7822/NeoWarp/desktop/chat/openui"
	swarmui "github.com/Rycen7822/NeoWarp/desktop/chat/swarm"
	"github.com/Rycen7822/NeoWarp/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/desktop/files"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/preview"
	"github.com/Rycen7822/NeoWarp/desktop/projects"
	"github.com/Rycen7822/NeoWarp/desktop/review"
	"github.com/Rycen7822/NeoWarp/desktop/toolbelt"
	deskws "github.com/Rycen7822/NeoWarp/desktop/workspace"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/Rycen7822/NeoWarp/runtime/edge"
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
	LeftFactories LeftPane = "factories"
)

type RightPane string

const (
	RightDiff     RightPane = "diff"
	RightBoard    RightPane = "board"
	RightSubagent RightPane = "subagent"
	RightSwarm    RightPane = "swarm"
)

const (
	defaultWorkbenchSidebarWidth float32 = 288
	filesPollLocalBase                   = 2 * time.Second
	filesPollRemoteBase                  = 3 * time.Second
	filesPollMaxInterval                 = 15 * time.Second
	gitPollMaxInterval                   = 6 * time.Second
)

func nextAdaptiveInterval(cur, base, maxInterval time.Duration) time.Duration {
	if base <= 0 {
		return cur
	}
	if maxInterval <= base {
		return base
	}
	if cur < base {
		cur = base
	}
	next := cur * 2
	if next <= 0 || next > maxInterval {
		return maxInterval
	}
	return next
}

func backoffInterval(cur, base, maxInterval time.Duration, adaptive bool) time.Duration {
	if !adaptive {
		return base
	}
	return nextAdaptiveInterval(cur, base, maxInterval)
}

func sendNonBlocking(ch chan struct{}) {
	if ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

func runPollLoop(
	ctx context.Context,
	nudge <-chan struct{},
	reset func() time.Duration,
	tick func() (time.Duration, bool),
) {
	timer := time.NewTimer(reset())
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-nudge:
			timer.Reset(reset())
		case <-timer.C:
			nextDelay, keepGoing := tick()
			if !keepGoing {
				return
			}
			timer.Reset(nextDelay)
		}
	}
}

const (
	PanePreview     InspectorPane = "preview"
	PaneReview      InspectorPane = "review"
	PaneDeclarative InspectorPane = "declarative"
	PaneApprovals   InspectorPane = "approvals"
	PaneChat        InspectorPane = "chat"
	PaneBotHome     InspectorPane = "bot_home"
	PaneFactory     InspectorPane = "factory"
	PaneBlank       InspectorPane = "blank"
	PaneTerminal    InspectorPane = "terminal"
)

type workbench struct {
	host       workspace.Host
	mapper     workspace.PathMapper
	gitService workspace.GitService
	lspMgr     *edge.RemoteLSP

	ade *ADEHost

	leftSidebar            *kit.SidebarState
	leftPane               *ui.Signal[LeftPane]
	rightPane              *ui.Signal[RightPane]
	botsCollapsed          *ui.Signal[bool]
	botsSplitPercent       *ui.Signal[float32]
	factoriesCollapsed     *ui.Signal[bool]
	factoriesSplitPercent  *ui.Signal[float32]
	projectsLoaded         atomic.Bool
	projectsRefreshPending atomic.Bool
	projectsCatalogSeq     atomic.Uint64
	boardsHydrated         atomic.Bool
	filesSyncSeq           atomic.Uint64
	filesRefreshInFlight   atomic.Bool
	filesPollMu            sync.Mutex
	filesPollCancel        context.CancelFunc
	filesPollNudge         chan struct{}
	filesPollInterval      time.Duration
	reviewMu               sync.RWMutex
	reviewHost             workspace.Host
	reviewGitSvc           workspace.GitService
	gitRefreshSeq          atomic.Uint64
	gitRefreshMu           sync.Mutex
	gitRefreshInFlight     bool
	gitRefreshDirty        bool
	gitRefreshDirtyFull    bool
	gitRefreshDirtyPaneID  string
	gitRefreshDirtySeq     uint64
	gitRefreshTimer        *time.Timer
	gitPollMu              sync.Mutex
	gitPollCancel          context.CancelFunc
	gitPollNudge           chan struct{}
	gitPollChangeSeq       atomic.Uint64
	gitPollInterval        time.Duration
	gitBgPollInterval      time.Duration
	gitPollActiveInterval  time.Duration
	gitPollVisible         bool
	gitPollHostKind        workspace.HostKind

	filesModel           *files.TreeModel
	projectsState        *projects.State
	toolbeltState        *toolbelt.State
	previewState         *preview.PanelState
	reviewState          *review.PanelState
	reviewToolSourceChat bool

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

	daemonClientCfg := sh.cfg.DaemonClientConfig
	prevOnNotif := daemonClientCfg.OnNotification
	daemonClientCfg.OnNotification = func(method string, params json.RawMessage) {
		if prevOnNotif != nil {
			prevOnNotif(method, params)
		}
		sh.handleFactoryDaemonNotification(method, params)
	}

	adeHost, adeErr := NewADEHost(ADEHostConfig{
		DataDir:              sh.cfg.DataDir,
		WorkspaceRoot:        repoRoot,
		Tokens:               tokens,
		DeclarativeCallbacks: sh.wrapDeclarativeCallbacks(sh.cfg.DeclarativeCallbacks),
		PolicyEngine:         sh.cfg.PolicyEngine,
		DaemonDialer:         sh.cfg.DaemonDialer,
		DaemonSpawner:        sh.cfg.DaemonSpawner,
		DaemonClientConfig:   daemonClientCfg,
		EdgeManager:          sh.cfg.EdgeManager,
		EdgeBinaryPath:       sh.cfg.EdgeBinaryPath,
		EdgeEndpoint:         sh.cfg.EdgeEndpoint,
		BotsKeepDaemonAlive:  stCopy.BotsKeepDaemonAlive,
		BotsActions:          sh.cfg.BotsActions,
		ApprovalsPostUI:      sh.uiCtx.Post,
		OnCopy:               sh.cfg.ClipboardCopy,
	})
	if adeErr != nil {
		return adeErr
	}
	lspMgr := edge.NewRemoteLSP(adeHost.EdgeManager(), wslsp.NewManager(wslsp.ManagerConfig{}))

	initialRightPane := RightDiff
	if layout.RightBoardOpen {
		initialRightPane = RightBoard
	}

	wb := &workbench{
		host:                  host,
		mapper:                mapper,
		gitService:            gitSvc,
		reviewHost:            host,
		reviewGitSvc:          gitSvc,
		lspMgr:                lspMgr,
		ade:                   adeHost,
		leftSidebar:           kit.NewSidebarState(tokens.Ruler, leftOpen, leftWidth),
		leftPane:              ui.NewSignal(LeftWorkspace),
		rightPane:             ui.NewSignal(initialRightPane),
		botsCollapsed:         ui.NewSignal(layout.BotsCollapsed),
		botsSplitPercent:      ui.NewSignal[float32](38),
		factoriesCollapsed:    ui.NewSignal(layout.FactoriesCollapsed),
		factoriesSplitPercent: ui.NewSignal[float32](34),
		projectsState:         projects.NewState(),
		toolbeltState:         toolbelt.NewState(),
		onExternalOpen:        sh.cfg.ExternalOpener,
		onCopyText:            sh.cfg.ClipboardCopy,
	}
	if wb.projectsState.SectionCollapsed != nil {
		wb.projectsState.SectionCollapsed.Set(layout.ProjectsCollapsed)
	}
	if len(layout.CollapsedProjects) > 0 && wb.projectsState.CollapsedProjects != nil {
		wb.projectsState.CollapsedProjects.Replace(layout.CollapsedProjects...)
	}
	wb.projectsState.OnCollapseChange = sh.persistSidebarLayout
	if wb.projectsState.DefaultAgent != nil {
		wb.projectsState.DefaultAgent.Set(stCopy.EffectiveChatDefaultAgent())
	}

	wb.filesModel = files.NewTreeModel(files.TreeConfig{
		Host:   host,
		Mapper: mapper,
		Reader: files.OSDirReader{},
		OnCopy: wb.onCopyText,
	})
	wb.previewState = preview.NewPanelState(preview.PanelConfig{
		Tokens:          tokens,
		Host:            host,
		Workspace:       wsMeta,
		Mapper:          mapper,
		LSP:             lspMgr,
		SQLiteInspector: adeHost.InspectSQLite,
		RootDir:         repoRoot,
		PostUI:          sh.uiCtx.Post,
		OnCopy: func(text string) error {
			if wb.onCopyText != nil {
				return wb.onCopyText(text)
			}
			sh.copyToClipboard(text)
			return nil
		},
		OnOpenExternal: func(link preview.ResolvedLink) error {
			return sh.openLinkExternal(link)
		},
		OnReveal: func(link preview.ResolvedLink) error {
			target, err := preview.ResolveLocalPath(link)
			if err != nil {
				return err
			}
			return preview.RevealInFileManager(target, false)
		},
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
	adeHost.SetChatLifecycleHook(func(_ string) {
		sh.scheduleProjectsCatalogRefresh()
	})
	adeHost.SetChatCommandsHook(func(sess *chatui.SessionState, commandsJSON string) {
		sh.applyLiveSlashCommands(sess, commandsJSON)
	})
	adeHost.SetChatTitleHook(func(sessionID, title, _ string) {
		sh.applyChatSessionTitleUI(sessionID, title)
	})
	adeHost.SetBotSessionChangedHook(func(_, _ string) {
		go func() {
			if sh.wb == nil || sh.wb.ade == nil || !sh.BotsEnabled() {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			client, err := sh.wb.ade.EnsureDaemonRunning(ctx, nil)
			if err != nil {
				return
			}
			sh.refreshBotSummariesWithClient(ctx, client)
		}()
	})
	adeHost.SetChatFileChangeHook(func(sessionID string) {
		sh.postUI(func() {
			sh.handleChatFileChange(sessionID)
		})
	})
	adeHost.SetChatToolChangesHook(func(sess *chatui.SessionState) {
		sh.syncReviewToolChangesForSession(sess, false)
	})
	adeHost.SetFeedEventHook(sh.updateFeedState)
	adeHost.SetSwarmEventHook(sh.handleSwarmEvent)
	adeHost.SetChannelStatusHook(sh.handleChannelStatusEvent)
	adeHost.SetDaemonReconnectHook(func(c *ipc.Client) {
		sh.handleDaemonReconnect(c)
		sh.handleFactoryDaemonReconnect(c)
	})
	adeHost.SetDaemonHelloHook(func(version, binaryHash string) {
		if sh.hotUpdate != nil {
			sh.hotUpdate.OnDaemonHello(version, binaryHash)
		}
	})
	if repoRoot != "" {
		if leftOpen && wb.leftPane.Peek() == LeftFiles {
			_ = wb.filesModel.SetRoot(ctx, repoRoot)
		} else {
			_ = wb.filesModel.SetRootDeferred(repoRoot)
		}
	}
	sh.wb = wb
	sh.bridge = newDesktopBridge(sh)
	if repoRoot != "" && sh.usesLiveLocalWorkspace() {
		sh.refreshGitAsync(repoRoot, "")
		sh.syncGitReviewAutoRefresh()
	}
	return nil
}

const gitRefreshDebounce = 120 * time.Millisecond

func (sh *Shell) activeReviewGitService() (workspace.Host, workspace.GitService) {
	if sh.wb == nil {
		return workspace.Host{Kind: workspace.HostLocal, ID: "local"}, nil
	}
	sh.wb.reviewMu.RLock()
	h := sh.wb.reviewHost
	svc := sh.wb.reviewGitSvc
	sh.wb.reviewMu.RUnlock()
	if h.Kind == "" {
		h = sh.wb.host
	}
	if svc == nil && h.Kind == workspace.HostLocal {
		svc = sh.wb.gitService
	}
	return h, svc
}

func (sh *Shell) openLinkExternal(link preview.ResolvedLink) error {
	target, err := preview.ResolveLocalPath(link)
	if err != nil {
		return err
	}
	if sh.wb != nil && sh.wb.onExternalOpen != nil {
		return sh.wb.onExternalOpen(link)
	}
	return preview.OpenWithOSDefault(target)
}

func (sh *Shell) resetGitRefreshSchedulerLocked() {
	if sh.wb.gitRefreshTimer != nil {
		sh.wb.gitRefreshTimer.Stop()
		sh.wb.gitRefreshTimer = nil
	}
	sh.wb.gitRefreshDirty = false
	sh.wb.gitRefreshDirtyFull = false
	sh.wb.gitRefreshDirtyPaneID = ""
	sh.wb.gitRefreshDirtySeq = 0
}

func (sh *Shell) clearReviewTarget(host workspace.Host) {
	if sh.wb == nil {
		return
	}
	if host.Kind == "" {
		host = sh.wb.host
	}
	var svc workspace.GitService
	if host.Kind == workspace.HostLocal {
		svc = sh.wb.gitService
	}
	sh.wb.reviewMu.Lock()
	changed := sh.wb.reviewHost != host || sh.wb.reviewGitSvc != svc ||
		(sh.wb.reviewState != nil && strings.TrimSpace(sh.wb.reviewState.RepoRoot()) != "")
	sh.wb.reviewHost = host
	sh.wb.reviewGitSvc = svc
	sh.wb.reviewMu.Unlock()

	sh.wb.gitRefreshSeq.Add(1)
	sh.wb.gitRefreshMu.Lock()
	sh.resetGitRefreshSchedulerLocked()
	sh.wb.gitRefreshMu.Unlock()
	sh.stopGitReviewAutoRefresh()
	if sh.wb.reviewState != nil {
		sh.wb.reviewState.SetRepoRoot("")
	}
	if sh.wb.toolbeltState != nil {
		sh.wb.toolbeltState.SetGitStatus(workspace.RepoStatus{})
	}
	if changed && sh.gitDiffRev != nil {
		sh.gitDiffRev.Set(sh.gitDiffRev.Peek() + 1)
	}
}

func (sh *Shell) applyReviewTarget(host workspace.Host, svc workspace.GitService, clean string, forceReset bool) {
	sh.wb.reviewMu.Lock()
	same := sh.wb.reviewHost == host && strings.TrimSpace(sh.wb.reviewState.RepoRoot()) == clean
	sh.wb.reviewHost = host
	sh.wb.reviewGitSvc = svc
	sh.wb.reviewMu.Unlock()
	if forceReset || !same {
		sh.wb.gitRefreshSeq.Add(1)
		sh.wb.gitRefreshMu.Lock()
		sh.resetGitRefreshSchedulerLocked()
		sh.wb.gitRefreshMu.Unlock()
		sh.wb.reviewState.SetRepoRoot(clean)
		if !forceReset && sh.gitDiffRev != nil {
			sh.gitDiffRev.Set(sh.gitDiffRev.Peek() + 1)
		}
	}
	sh.syncGitReviewAutoRefresh()
}

func (sh *Shell) setReviewTarget(host workspace.Host, repoRoot string) {
	if sh.wb == nil || sh.wb.reviewState == nil {
		return
	}
	clean := strings.TrimSpace(repoRoot)
	if clean == "" {
		return
	}
	if host.Kind == "" {
		host = sh.wb.host
	}
	var svc workspace.GitService
	switch host.Kind {
	case workspace.HostWSL:
		if workspace.ClassifyPath(clean) != workspace.PathLinux {
			return
		}
		if s, err := coreprojects.NewWSLGitService(host.Distro); err == nil {
			svc = s
		} else {
			return
		}
	case workspace.HostLocal:
		svc = sh.wb.gitService
	default:
		return
	}
	sh.applyReviewTarget(host, svc, clean, false)
	if host.Kind == workspace.HostWSL || sh.usesLiveLocalWorkspace() {
		sh.refreshGitAsync(clean, "")
	}
}

func (sh *Shell) handleChatFileChange(sessionID string) {
	if sh.closed.Load() || sh.wb == nil || sh.wb.reviewState == nil {
		return
	}
	if strings.TrimSpace(sh.wb.reviewState.RepoRoot()) == "" && strings.TrimSpace(sessionID) != "" {
		if active := sh.activeChatSessionForReview(); active != nil && active.SessionID == strings.TrimSpace(sessionID) {
			if root, host, _ := sh.resolveChatPreviewContext(active, ""); strings.TrimSpace(root) != "" {
				sh.setReviewTarget(host, root)
			}
		}
	}
	sh.notifyGitPollActivity()
	sh.scheduleGitReviewRefresh(100 * time.Millisecond)
}

func (sh *Shell) scheduleGitReviewRefresh(delay time.Duration) {
	if sh.closed.Load() || sh.wb == nil || sh.wb.reviewState == nil {
		return
	}
	root := strings.TrimSpace(sh.wb.reviewState.RepoRoot())
	if root == "" {
		return
	}
	host, gitSvc := sh.activeReviewGitService()
	if gitSvc == nil || host.Kind == workspace.HostRemote {
		return
	}
	if host.Kind == workspace.HostLocal && !sh.usesLiveLocalWorkspace() && sh.cfg.GitService == nil {
		return
	}
	sh.refreshGitWithDelay(root, "", delay)
}

func (sh *Shell) refreshGitAsync(targetDir, paneID string) {
	sh.refreshGitWithDelay(targetDir, paneID, gitRefreshDebounce)
}

func (sh *Shell) refreshGitWithDelay(targetDir, paneID string, delay time.Duration) {
	if sh.closed.Load() || sh.wb == nil || strings.TrimSpace(targetDir) == "" {
		return
	}
	wb := sh.wb
	if delay <= 0 {
		delay = gitRefreshDebounce
	}
	comp, baseRef, fullDiff := sh.snapshotGitRefreshParams(false)
	expectedSeq := wb.gitRefreshSeq.Load()
	_, gitSvc := sh.activeReviewGitService()
	wb.gitRefreshMu.Lock()
	if wb.gitRefreshTimer != nil {
		wb.gitRefreshTimer.Stop()
	}
	wb.gitRefreshTimer = time.AfterFunc(delay, func() {
		if sh.closed.Load() || sh.wb != wb || wb.gitRefreshSeq.Load() != expectedSeq {
			return
		}
		if sh.uiCtx.Post(func() {
			if sh.closed.Load() || sh.wb != wb || wb.gitRefreshSeq.Load() != expectedSeq {
				return
			}
			curComp, curBaseRef, curFullDiff := sh.snapshotGitRefreshParams(false)
			_, curGitSvc := sh.activeReviewGitService()
			curRoot := targetDir
			if sh.wb.reviewState != nil {
				if r := strings.TrimSpace(sh.wb.reviewState.RepoRoot()); r != "" {
					curRoot = r
				}
			}
			sh.startGitRefresh(curRoot, paneID, expectedSeq, curGitSvc, curComp, curBaseRef, curFullDiff)
		}) {
			return
		}
		sh.startGitRefresh(targetDir, paneID, expectedSeq, gitSvc, comp, baseRef, fullDiff)
	})
	wb.gitRefreshMu.Unlock()
}

func (sh *Shell) runGitRefresh(targetDir, paneID string, forceFull bool) {
	if sh.closed.Load() || sh.wb == nil || strings.TrimSpace(targetDir) == "" {
		return
	}
	wb := sh.wb
	wb.gitRefreshMu.Lock()
	if wb.gitRefreshTimer != nil {
		wb.gitRefreshTimer.Stop()
		wb.gitRefreshTimer = nil
	}
	wb.gitRefreshMu.Unlock()
	comp, baseRef, fullDiff := sh.snapshotGitRefreshParams(forceFull)
	expectedSeq := wb.gitRefreshSeq.Load()
	_, gitSvc := sh.activeReviewGitService()
	sh.startGitRefresh(targetDir, paneID, expectedSeq, gitSvc, comp, baseRef, fullDiff)
}

func (sh *Shell) isGitReviewVisible() bool {
	if sh == nil || sh.wb == nil {
		return false
	}
	if sh.rightBoardOpen != nil && sh.rightBoardOpen.Peek() &&
		sh.wb.rightPane != nil && sh.wb.rightPane.Peek() == RightDiff {
		return true
	}
	return sh.mode != nil && sh.inspector != nil &&
		sh.mode.Peek() == ModeSplit && sh.inspector.Peek() == PaneReview
}

func (sh *Shell) snapshotGitRefreshParams(forceFull bool) (review.ComparisonMode, string, bool) {
	revState := sh.wb.reviewState
	comp := revState.ComparisonMode()
	baseRef := revState.BaseRef()
	fullDiff := forceFull || sh.isGitReviewVisible()
	return comp, baseRef, fullDiff
}

func (sh *Shell) startGitRefresh(
	targetDir, paneID string,
	expectedSeq uint64,
	gitSvc workspace.GitService,
	comp review.ComparisonMode,
	baseRef string,
	fullDiff bool,
) {
	if sh.closed.Load() || sh.wb == nil || strings.TrimSpace(targetDir) == "" {
		return
	}
	wb := sh.wb
	wb.gitRefreshMu.Lock()
	if wb.gitRefreshSeq.Load() != expectedSeq {
		wb.gitRefreshMu.Unlock()
		return
	}
	if wb.gitRefreshInFlight {
		if wb.gitRefreshDirtySeq != expectedSeq {
			wb.gitRefreshDirtyFull = false
			wb.gitRefreshDirtyPaneID = ""
		}
		wb.gitRefreshDirty = true
		if fullDiff {
			wb.gitRefreshDirtyFull = true
		}
		if paneID != "" {
			wb.gitRefreshDirtyPaneID = paneID
		}
		wb.gitRefreshDirtySeq = expectedSeq
		wb.gitRefreshMu.Unlock()
		return
	}
	wb.gitRefreshInFlight = true
	wb.gitRefreshMu.Unlock()

	revState := wb.reviewState
	parentCtx := sh.lifeCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	go func() {
		ctx, cancel := context.WithTimeout(parentCtx, workspace.ReviewReadTimeout)
		defer cancel()
		defer func() {
			wb.gitRefreshMu.Lock()
			wb.gitRefreshInFlight = false
			dirty := wb.gitRefreshDirty
			force := wb.gitRefreshDirtyFull
			nextPaneID := wb.gitRefreshDirtyPaneID
			dirtySeq := wb.gitRefreshDirtySeq
			wb.gitRefreshDirty = false
			wb.gitRefreshDirtyFull = false
			wb.gitRefreshDirtyPaneID = ""
			wb.gitRefreshDirtySeq = 0
			wb.gitRefreshMu.Unlock()

			if dirty && !sh.closed.Load() && sh.wb == wb && wb.gitRefreshSeq.Load() == dirtySeq {
				sh.postUI(func() {
					if sh.closed.Load() || sh.wb == nil || sh.wb.reviewState == nil || wb.gitRefreshSeq.Load() != dirtySeq {
						return
					}
					if root := strings.TrimSpace(sh.wb.reviewState.RepoRoot()); root != "" {
						sh.runGitRefresh(root, nextPaneID, force)
					}
				})
			}
		}()
		if ctx.Err() != nil || sh.closed.Load() || gitSvc == nil || wb.gitRefreshSeq.Load() != expectedSeq {
			return
		}
		var snap review.WorktreeSnapshot
		if fullDiff {
			snap = review.FetchWorktreeSnapshot(ctx, targetDir, comp, baseRef, gitSvc)
		} else {
			snap = review.FetchWorktreeSummary(ctx, targetDir, comp, baseRef, gitSvc)
		}
		if ctx.Err() != nil || sh.closed.Load() || wb.gitRefreshSeq.Load() != expectedSeq {
			return
		}
		sh.postUI(func() {
			if sh.closed.Load() || sh.wb == nil || sh.wb.reviewState != revState || wb.gitRefreshSeq.Load() != expectedSeq {
				return
			}
			if snap.StatusOnly && snap.Err == nil && sh.isGitReviewVisible() {
				if revState.ApplyWorktreeSnapshot(snap) {
					sh.notifyGitPollActivity()
					sh.syncGitStatusUI(paneID)
				}
				if root := strings.TrimSpace(revState.RepoRoot()); root != "" {
					sh.runGitRefresh(root, paneID, true)
				}
				return
			}
			if !revState.ApplyWorktreeSnapshot(snap) {
				return
			}
			sh.notifyGitPollActivity()
			sh.syncGitStatusUI(paneID)
		})
	}()
}

func (sh *Shell) nudgeGitPoller() {
	if sh == nil || sh.wb == nil {
		return
	}
	sh.wb.gitPollMu.Lock()
	ch := sh.wb.gitPollNudge
	sh.wb.gitPollMu.Unlock()
	sendNonBlocking(ch)
}

func (sh *Shell) notifyGitPollActivity() {
	if sh == nil || sh.wb == nil {
		return
	}
	sh.wb.gitPollChangeSeq.Add(1)
	sh.nudgeGitPoller()
}

func (sh *Shell) stopGitReviewAutoRefresh() {
	if sh.wb == nil {
		return
	}
	sh.wb.gitPollMu.Lock()
	cancel := sh.wb.gitPollCancel
	sh.wb.gitPollCancel = nil
	sh.wb.gitPollNudge = nil
	sh.wb.gitPollVisible = false
	sh.wb.gitPollHostKind = ""
	sh.wb.gitPollActiveInterval = 0
	sh.wb.gitPollMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func gitReviewPollInterval(
	visible bool,
	hostKind workspace.HostKind,
	customVisible, customBg time.Duration,
) time.Duration {
	if visible {
		if customVisible > 0 {
			return customVisible
		}
		if hostKind == workspace.HostWSL {
			return 2 * time.Second
		}
		return 1500 * time.Millisecond
	}
	if customBg > 0 {
		return customBg
	}
	return 0
}

func (sh *Shell) syncGitReviewAutoRefresh() {
	if sh.closed.Load() || sh.wb == nil || sh.wb.reviewState == nil {
		sh.stopGitReviewAutoRefresh()
		return
	}
	visible := sh.isGitReviewVisible()
	root := strings.TrimSpace(sh.wb.reviewState.RepoRoot())
	host, gitSvc := sh.activeReviewGitService()
	canPoll := root != "" && gitSvc != nil && host.Kind != workspace.HostRemote &&
		(host.Kind == workspace.HostWSL || sh.usesLiveLocalWorkspace() || sh.cfg.GitService != nil)
	if !canPoll {
		sh.stopGitReviewAutoRefresh()
		return
	}
	sh.wb.gitPollMu.Lock()
	interval := gitReviewPollInterval(visible, host.Kind, sh.wb.gitPollInterval, sh.wb.gitBgPollInterval)
	isCustom := (visible && sh.wb.gitPollInterval > 0) || (!visible && sh.wb.gitBgPollInterval > 0)
	if interval <= 0 {
		oldCancel := sh.wb.gitPollCancel
		sh.wb.gitPollCancel = nil
		sh.wb.gitPollNudge = nil
		sh.wb.gitPollVisible = false
		sh.wb.gitPollHostKind = ""
		sh.wb.gitPollActiveInterval = 0
		sh.wb.gitPollMu.Unlock()
		if oldCancel != nil {
			oldCancel()
		}
		return
	}
	if sh.wb.gitPollCancel != nil &&
		sh.wb.gitPollVisible == visible &&
		sh.wb.gitPollHostKind == host.Kind &&
		sh.wb.gitPollActiveInterval == interval {
		nudge := sh.wb.gitPollNudge
		sh.wb.gitPollMu.Unlock()
		sendNonBlocking(nudge)
		return
	}
	oldCancel := sh.wb.gitPollCancel
	pollCtx, cancel := context.WithCancel(sh.lifecycleCtx())
	nudgeCh := make(chan struct{}, 1)
	sh.wb.gitPollCancel = cancel
	sh.wb.gitPollNudge = nudgeCh
	sh.wb.gitPollVisible = visible
	sh.wb.gitPollHostKind = host.Kind
	sh.wb.gitPollActiveInterval = interval
	sh.wb.gitPollMu.Unlock()
	if oldCancel != nil {
		oldCancel()
	}

	adaptive := !isCustom
	go func() {
		var curInterval time.Duration
		var lastChangeSeq uint64
		runPollLoop(pollCtx, nudgeCh, func() time.Duration {
			curInterval = interval
			lastChangeSeq = sh.wb.gitPollChangeSeq.Load()
			return curInterval
		}, func() (time.Duration, bool) {
			if sh.closed.Load() || sh.wb == nil {
				return 0, false
			}
			if sh.isWindowPollingSuppressed() {
				curInterval = backoffInterval(curInterval, interval, gitPollMaxInterval, adaptive)
				return curInterval, true
			}
			if curSeq := sh.wb.gitPollChangeSeq.Load(); curSeq != lastChangeSeq {
				lastChangeSeq = curSeq
				curInterval = interval
			} else {
				curInterval = backoffInterval(curInterval, interval, gitPollMaxInterval, adaptive)
			}
			sh.postUI(func() {
				if sh.closed.Load() || sh.wb == nil || sh.wb.reviewState == nil || sh.isWindowPollingSuppressed() {
					return
				}
				if curRoot := strings.TrimSpace(sh.wb.reviewState.RepoRoot()); curRoot != "" {
					sh.runGitRefresh(curRoot, "", sh.isGitReviewVisible())
				}
			})
			return curInterval, true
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
	if pane == PaneReview {
		if sh.mode != nil && sh.mode.Peek() == ModeSplit && sh.inspector != nil &&
			(sh.inspector.Peek() == PaneChat || sh.inspector.Peek() == PaneReview) {
			sh.mode.Set(ModeTerminal)
		}
		if sh.inspector != nil {
			sh.inspector.Set(PaneReview)
		}
		sh.OpenRightSidebar(RightDiff)
		sh.syncBotHomeOpenIndicators()
		return
	}
	sh.inspector.Set(pane)
	if sh.mode.Peek() != ModeSplit {
		sh.mode.Set(ModeSplit)
	}
	sh.syncGitReviewAutoRefresh()
	sh.syncBotHomeOpenIndicators()
}

func (sh *Shell) closeWorkbench() {
	if sh.wb == nil {
		return
	}
	sh.stopFilesAutoRefresh()
	sh.stopGitReviewAutoRefresh()
	sh.wb.gitRefreshMu.Lock()
	if sh.wb.gitRefreshTimer != nil {
		sh.wb.gitRefreshTimer.Stop()
		sh.wb.gitRefreshTimer = nil
	}
	sh.wb.gitRefreshMu.Unlock()
	if sh.wb.previewState != nil {
		sh.wb.previewState.ClearPreview()
	}
	if sh.wb.filesModel != nil {
		_ = sh.wb.filesModel.Close()
	}
	if sh.wb.lspMgr != nil {
		if !sh.keepSharedHostsOnClose() &&
			sh.wb.ade != nil && sh.wb.ade.EdgeManager() != nil && sh.wb.ade.EdgeManager().Connected() {
			shutCtx, shutCancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, _ = sh.wb.lspMgr.Shutdown(shutCtx, rpcv1.LSPShutdownParams{All: true})
			shutCancel()
		}
		_ = sh.wb.lspMgr.Close()
	}
	if sh.wb.ade != nil {
		_ = sh.wb.ade.Close(context.Background())
	}
	sh.closeFactoryHost()
}

func (sh *Shell) PathMapper() workspace.PathMapper { return sh.wb.mapper }

func (sh *Shell) GitService() workspace.GitService { return sh.wb.gitService }

func (sh *Shell) LSPManager() *edge.RemoteLSP { return sh.wb.lspMgr }

func (sh *Shell) LeftSidebarState() *kit.SidebarState { return sh.wb.leftSidebar }

func (sh *Shell) LeftPane() LeftPane { return sh.wb.leftPane.Peek() }

func sortedSetKeys(set *ui.Set[string]) []string {
	if set == nil {
		return nil
	}
	keys := set.PeekKeys()
	if len(keys) == 0 {
		return nil
	}
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		if trimmed := strings.TrimSpace(k); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (sh *Shell) savedCollapsedBots() []string {
	if sh == nil {
		return nil
	}
	sh.mu.RLock()
	saved := slices.Clone(sh.settings.Layout.CollapsedBots)
	sh.mu.RUnlock()
	return saved
}

func (sh *Shell) applySidebarLayoutFields(layout *config.WindowLayout) {
	if sh == nil || sh.wb == nil || layout == nil {
		return
	}
	if sh.wb.leftSidebar != nil {
		layout.SidebarOpen = sh.wb.leftSidebar.IsOpen()
		layout.SidebarWidth = int(sh.wb.leftSidebar.CurrentWidth())
	}
	if sh.wb.botsCollapsed != nil {
		layout.BotsCollapsed = sh.wb.botsCollapsed.Peek()
	}
	if sh.wb.factoriesCollapsed != nil {
		layout.FactoriesCollapsed = sh.wb.factoriesCollapsed.Peek()
	}
	if sh.wb.projectsState != nil {
		if sh.wb.projectsState.SectionCollapsed != nil {
			layout.ProjectsCollapsed = sh.wb.projectsState.SectionCollapsed.Peek()
		}
		layout.CollapsedProjects = sortedSetKeys(sh.wb.projectsState.CollapsedProjects)
	}
	if sh.wb.ade != nil {
		if mod := sh.wb.ade.BotsModule(); mod != nil && mod.State != nil && mod.State.CollapsedBots != nil {
			layout.CollapsedBots = sortedSetKeys(mod.State.CollapsedBots)
		}
	}
}

func (sh *Shell) persistSidebarLayout() {
	if sh == nil || sh.closed.Load() || sh.wb == nil {
		return
	}
	sh.mu.RLock()
	snap := sh.settings.Layout
	sh.mu.RUnlock()
	sh.applySidebarLayoutFields(&snap)

	sh.mu.Lock()
	sh.settings.Layout.SidebarOpen = snap.SidebarOpen
	sh.settings.Layout.SidebarWidth = snap.SidebarWidth
	sh.settings.Layout.BotsCollapsed = snap.BotsCollapsed
	sh.settings.Layout.FactoriesCollapsed = snap.FactoriesCollapsed
	sh.settings.Layout.ProjectsCollapsed = snap.ProjectsCollapsed
	sh.settings.Layout.CollapsedBots = slices.Clone(snap.CollapsedBots)
	sh.settings.Layout.CollapsedProjects = slices.Clone(snap.CollapsedProjects)
	layoutCopy := sh.settings.Layout
	settingsCopy := sh.settings
	store := sh.store
	sh.mu.Unlock()
	if store == nil {
		return
	}
	if ls, ok := store.(interface {
		SaveLayout(context.Context, config.WindowLayout) error
	}); ok {
		_ = ls.SaveLayout(context.Background(), layoutCopy)
		return
	}
	_ = sh.saveSettings(context.Background(), settingsCopy)
}

func (sh *Shell) setBotsCollapsed(collapsed bool) {
	if sh == nil || sh.wb == nil || sh.wb.botsCollapsed == nil {
		return
	}
	if sh.wb.botsCollapsed.Peek() == collapsed {
		return
	}
	sh.wb.botsCollapsed.Set(collapsed)
	sh.persistSidebarLayout()
}

func (sh *Shell) setFactoriesCollapsed(collapsed bool) {
	if sh == nil || sh.wb == nil || sh.wb.factoriesCollapsed == nil {
		return
	}
	if sh.wb.factoriesCollapsed.Peek() == collapsed {
		return
	}
	sh.wb.factoriesCollapsed.Set(collapsed)
	sh.persistSidebarLayout()
}

func (sh *Shell) selectLeftPane(pane LeftPane) bool {
	switch pane {
	case LeftBots:
		if !sh.BotsEnabled() {
			return false
		}
		if sh.ensureBotsModule() != nil {
			sh.bumpBots()
		}
		sh.setBotsCollapsed(false)
		sh.wb.leftPane.Set(LeftWorkspace)
		sh.syncFilesAutoRefresh()
		sh.maybeLoadProjectsCatalogAsync(false)
		return true
	case LeftFactories:
		if !sh.FactoryVisible() {
			return false
		}
		sh.setFactoriesCollapsed(false)
		sh.wb.leftPane.Set(LeftWorkspace)
		sh.syncFilesAutoRefresh()
		sh.maybeLoadProjectsCatalogAsync(false)
		sh.ensureFactoryState()
		sh.refreshFactoriesIfConnectedAsync()
		return true
	case LeftProjects:
		if sh.wb.projectsState != nil && sh.wb.projectsState.SectionCollapsed != nil &&
			sh.wb.projectsState.SectionCollapsed.Peek() {
			sh.wb.projectsState.SectionCollapsed.Set(false)
			sh.persistSidebarLayout()
		}
		sh.wb.leftPane.Set(LeftWorkspace)
		sh.syncFilesAutoRefresh()
		sh.maybeLoadProjectsCatalogAsync(false)
		return true
	case LeftWorkspace:
		sh.wb.leftPane.Set(LeftWorkspace)
		sh.syncFilesAutoRefresh()
		sh.maybeLoadProjectsCatalogAsync(false)
		return true
	default:
		seqBefore := sh.wb.filesSyncSeq.Load()
		sh.syncFilesRootToActiveContext()
		sh.wb.leftPane.Set(LeftFiles)
		if sh.wb.filesModel != nil && sh.wb.filesModel.HasPendingRoot() {
			_ = sh.wb.filesModel.EnsureRootLoaded(context.Background())
		} else if sh.wb.filesSyncSeq.Load() == seqBefore {
			sh.refreshFilesModelAsync()
		}
		sh.syncFilesAutoRefresh()
		return true
	}
}

func (sh *Shell) isFilesSidebarVisible() bool {
	return sh != nil && sh.wb != nil &&
		sh.wb.leftSidebar != nil && sh.wb.leftSidebar.IsOpen() &&
		sh.wb.leftPane != nil && sh.wb.leftPane.Peek() == LeftFiles
}

func (sh *Shell) nudgeFilesPoller() {
	if sh == nil || sh.wb == nil {
		return
	}
	sh.wb.filesPollMu.Lock()
	ch := sh.wb.filesPollNudge
	sh.wb.filesPollMu.Unlock()
	sendNonBlocking(ch)
}

func (sh *Shell) filesPollBaseInterval(customInterval time.Duration) (time.Duration, bool) {
	if customInterval > 0 {
		return customInterval, false
	}
	if sh != nil && sh.wb != nil && sh.wb.filesModel != nil && sh.wb.filesModel.Host().Kind != workspace.HostLocal {
		return filesPollRemoteBase, true
	}
	return filesPollLocalBase, true
}

func (sh *Shell) stopFilesAutoRefresh() {
	if sh.wb == nil {
		return
	}
	sh.wb.filesPollMu.Lock()
	cancel := sh.wb.filesPollCancel
	sh.wb.filesPollCancel = nil
	sh.wb.filesPollNudge = nil
	sh.wb.filesPollMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (sh *Shell) syncFilesAutoRefresh() {
	if sh.wb == nil || sh.wb.leftSidebar == nil || sh.wb.leftPane == nil || sh.wb.filesModel == nil {
		return
	}
	want := !sh.closed.Load() && sh.wb.leftSidebar.IsOpen() && sh.wb.leftPane.Peek() == LeftFiles
	if !want {
		sh.stopFilesAutoRefresh()
		return
	}
	sh.wb.filesPollMu.Lock()
	if sh.wb.filesPollCancel != nil {
		nudge := sh.wb.filesPollNudge
		sh.wb.filesPollMu.Unlock()
		sendNonBlocking(nudge)
		return
	}
	pollCtx, cancel := context.WithCancel(sh.lifecycleCtx())
	nudgeCh := make(chan struct{}, 1)
	sh.wb.filesPollCancel = cancel
	sh.wb.filesPollNudge = nudgeCh
	customInterval := sh.wb.filesPollInterval
	sh.wb.filesPollMu.Unlock()

	go func() {
		var curInterval time.Duration
		var lastSeq uint64
		runPollLoop(pollCtx, nudgeCh, func() time.Duration {
			curInterval, _ = sh.filesPollBaseInterval(customInterval)
			lastSeq = sh.wb.filesSyncSeq.Load()
			return curInterval
		}, func() (time.Duration, bool) {
			if sh.closed.Load() || sh.wb == nil {
				return 0, false
			}
			base, adaptive := sh.filesPollBaseInterval(customInterval)
			if sh.isWindowPollingSuppressed() {
				curInterval = backoffInterval(curInterval, base, filesPollMaxInterval, adaptive)
				return curInterval, true
			}
			if curSeq := sh.wb.filesSyncSeq.Load(); curSeq != lastSeq {
				lastSeq = curSeq
				curInterval = base
			}
			changed, ran := sh.runFilesRefreshOnce(pollCtx)
			if pollCtx.Err() != nil {
				return 0, false
			}
			if curSeq := sh.wb.filesSyncSeq.Load(); changed || curSeq != lastSeq {
				lastSeq = curSeq
				curInterval = base
			} else if ran {
				curInterval = backoffInterval(curInterval, base, filesPollMaxInterval, adaptive)
			} else if !adaptive {
				curInterval = base
			}
			return curInterval, true
		})
	}()
}

func (sh *Shell) refreshFilesModelAsync() {
	if sh.closed.Load() || sh.wb == nil || sh.wb.filesModel == nil {
		return
	}
	go func() {
		_, _ = sh.runFilesRefreshOnce(nil)
	}()
}

func (sh *Shell) runFilesRefreshOnce(parent context.Context) (changed bool, ran bool) {
	if sh.closed.Load() || sh.wb == nil || sh.wb.filesModel == nil {
		return false, false
	}
	if !sh.wb.filesRefreshInFlight.CompareAndSwap(false, true) {
		return false, false
	}
	defer sh.wb.filesRefreshInFlight.Store(false)
	seq := sh.wb.filesSyncSeq.Load()
	model := sh.wb.filesModel
	if parent == nil {
		parent = sh.lifecycleCtx()
	}
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	listings, dirChanged, _ := model.ReadLoadedDirsIfChanged(ctx)
	if ctx.Err() != nil || !dirChanged || len(listings) == 0 || sh.closed.Load() || sh.wb == nil || sh.wb.filesSyncSeq.Load() != seq {
		return false, true
	}
	sh.postUI(func() {
		if sh.closed.Load() || sh.wb == nil || sh.wb.filesModel != model || sh.wb.filesSyncSeq.Load() != seq {
			return
		}
		model.ApplyLoadedDirs(listings)
	})
	return true, true
}

func (sh *Shell) OpenLeftPane(pane LeftPane) {
	if sh.selectLeftPane(pane) {
		sh.wb.leftSidebar.SetOpen(true)
		sh.syncFilesAutoRefresh()
		sh.persistSidebarLayout()
	}
}

func (sh *Shell) ToggleLeftPane(pane LeftPane) {
	if pane == LeftBots && !sh.BotsEnabled() {
		return
	}
	if pane == LeftFactories && !sh.FactoryVisible() {
		return
	}
	target := pane
	if target == LeftProjects || target == LeftBots || target == LeftFactories {
		target = LeftWorkspace
	}
	if sh.wb.leftSidebar.IsOpen() && sh.wb.leftPane.Peek() == target {
		sh.wb.leftSidebar.SetOpen(false)
		sh.syncFilesAutoRefresh()
		sh.persistSidebarLayout()
		return
	}
	sh.OpenLeftPane(pane)
}

func (sh *Shell) ToggleSidebar() {
	if sh.wb == nil || sh.wb.leftSidebar == nil {
		return
	}
	next := !sh.wb.leftSidebar.IsOpen()
	sh.wb.leftSidebar.SetOpen(next)
	sh.persistSidebarLayout()
	if next {
		if sh.wb.leftPane != nil && sh.wb.leftPane.Peek() != LeftFiles {
			sh.maybeLoadProjectsCatalogAsync(false)
			sh.maybeLoadFactoriesAsync()
		} else if sh.wb.filesModel != nil && sh.wb.filesModel.HasPendingRoot() {
			_ = sh.wb.filesModel.EnsureRootLoaded(context.Background())
		} else {
			sh.refreshFilesModelAsync()
		}
		sh.syncFilesAutoRefresh()
		return
	}
	sh.syncFilesAutoRefresh()
	sh.postUI(sh.focusActiveTerminal)
}

// ToggleGitReview toggles the Diff tab in the unified right sidebar.
func (sh *Shell) ToggleGitReview() {
	if sh.wb == nil {
		return
	}
	if sh.RightSidebarOpen() && sh.RightPane() == RightDiff {
		sh.SetRightSidebarOpen(false)
		sh.postUI(sh.focusActiveTerminal)
		return
	}
	sh.openInspectorPane(PaneReview)
}

func (sh *Shell) ToolbeltState() *toolbelt.State { return sh.wb.toolbeltState }

func (sh *Shell) PreviewState() *preview.PanelState { return sh.wb.previewState }

func (sh *Shell) ReviewState() *review.PanelState { return sh.wb.reviewState }

func (sh *Shell) ADE() *ADEHost {
	if sh.wb == nil {
		return nil
	}
	return sh.wb.ade
}

func (sh *Shell) ADEDiagnostics() ADEDiagnostics {
	if sh.wb == nil || sh.wb.ade == nil {
		return ADEDiagnostics{BasicModeClean: true}
	}
	return sh.wb.ade.Diagnostics()
}

// DeactivateAllOptional tears down all optional ADE modules back to zero-overhead basic mode.
func (sh *Shell) DeactivateAllOptional(ctx context.Context) error {
	if sh.wb == nil || sh.wb.ade == nil {
		return nil
	}
	wasChat := sh.ActiveChatTabID() != ""
	var removedChatIDs []string
	var removedSessionIDs []string
	if sh.chatTabs != nil {
		for _, entry := range sh.chatTabs.Peek() {
			removedChatIDs = append(removedChatIDs, entry.ID)
			if entry.SessionID != "" {
				removedSessionIDs = append(removedSessionIDs, entry.SessionID)
			}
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
	prevSplitChatID := sh.splitChatID
	sh.splitChatID = ""
	sh.mu.Unlock()
	for _, sid := range removedSessionIDs {
		sh.releaseChatSwarm(sid)
	}
	if prevSplitChatID != "" {
		sh.releaseChatSwarm(prevSplitChatID)
	}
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
	sh.syncOpenChatsToSidebar()
	sh.syncActiveContextFromCurrentTab(false)
	if sh.botsEnabledSig != nil {
		sh.botsEnabledSig.Set(false)
	}
	if sh.statusPills != nil {
		sh.statusPills.Clear()
	}
	if sh.toasts != nil {
		sh.toasts.Clear()
	}
	sh.livestreamSuspended.Store(true)
	sh.surfaceDeactGen.Add(1)
	if sh.rightBoardOpen != nil {
		sh.rightBoardOpen.Set(false)
	}
	if sh.rightBoardExpanded != nil {
		sh.rightBoardExpanded.Set(false)
	}
	if sh.rightBoardExpandPrompt != nil {
		sh.rightBoardExpandPrompt.Set(false)
	}
	sh.syncGitReviewAutoRefresh()
	if sh.warehouseDialogOpen != nil {
		sh.warehouseDialogOpen.Set(false)
	}
	if sh.saveWarehouseOpen != nil {
		sh.saveWarehouseOpen.Set(false)
	}
	sh.boardsSyncSeq.Add(1)
	if sh.boardsSig != nil {
		sh.boardsSig.Set(nil)
	}
	sh.clearFeedLeaseEntries()
	sh.clearFeedStatesCache()
	sh.warehouseSyncSeq.Add(1)
	if sh.warehouseSig != nil {
		sh.warehouseSig.Set(nil)
	}
	sh.clearPendingSurfaceUI()
	sh.wb.boardsHydrated.Store(false)
	sh.wb.projectsLoaded.Store(false)
	err := sh.wb.ade.DeactivateAllOptional(ctx)
	sh.closeLivestreamRegistry()
	sh.resetFactoryHostState()
	switch sh.inspector.Peek() {
	case PaneDeclarative, PaneApprovals, PaneChat, PaneBotHome, PaneFactory:
		sh.inspector.Set(PaneEditor)
	}
	sh.bumpBots()
	sh.bumpTabs()
	sh.bumpChrome()
	return err
}

func (sh *Shell) OpenDeclarativePane() *declarative.DeclarativeHost {
	if sh.wb == nil || sh.wb.ade == nil {
		return nil
	}
	dh := sh.wb.ade.DeclarativeHost()
	sh.openInspectorPane(PaneDeclarative)
	return dh
}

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

// SetWorkspaceRoot updates Files, Git Review, and LSP roots without remounting shell chrome.
func (sh *Shell) SetWorkspaceRoot(ctx context.Context, rootDir string) error {
	clean := strings.TrimSpace(rootDir)
	if clean == "" {
		return nil
	}
	sh.wb.filesSyncSeq.Add(1)
	sh.nudgeFilesPoller()
	sh.wb.filesModel.SetHost(sh.wb.host, sh.wb.mapper, files.OSDirReader{})
	sh.wb.lspMgr.AnnotateWorkspace(workspace.WorkspaceID("local-default"), clean)
	if sh.wb.reviewState != nil {
		sh.applyReviewTarget(sh.wb.host, sh.wb.gitService, clean, true)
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
	if sh.isFilesSidebarVisible() {
		return sh.wb.filesModel.SetRoot(ctx, clean)
	}
	return sh.wb.filesModel.SetRootDeferred(clean)
}

func (sh *Shell) OpenPreviewPath(ctx context.Context, rawPath, baseDir string) error {
	return sh.OpenPreviewPathForHost(ctx, rawPath, baseDir, sh.wb.host, sh.wb.mapper, true)
}

func (sh *Shell) OpenPreviewPathForHost(
	ctx context.Context,
	rawPath, baseDir string,
	host workspace.Host,
	mapper workspace.PathMapper,
	focus bool,
) error {
	if sh.wb == nil || sh.wb.previewState == nil {
		return fmt.Errorf("desktop: preview panel unavailable")
	}
	if host.Kind == "" {
		host = sh.wb.host
	}
	if mapper == nil {
		if host == sh.wb.host && sh.wb.mapper != nil {
			mapper = sh.wb.mapper
		} else {
			mapper = wspath.DefaultPathMapper(host)
		}
	}
	sh.wb.previewState.SetRootDir(baseDir)
	link, err := preview.ResolveLink(rawPath, baseDir, host, mapper)
	if err != nil {
		return err
	}
	openErr := sh.wb.previewState.OpenLink(ctx, link)
	if focus {
		sh.settingsState.Active.Set(false)
		sh.openInspectorPane(PanePreview)
	}
	return openErr
}

// HandleTerminalLink routes plain click to right Preview and Ctrl/Cmd+Click to the shell-free OS opener.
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

func (sh *Shell) RefreshGitReview(ctx context.Context) error {
	if sh.wb == nil || sh.wb.reviewState == nil {
		return nil
	}
	if strings.TrimSpace(sh.wb.reviewState.RepoRoot()) == "" {
		sh.syncGitStatusUI("")
		return nil
	}
	_, svc := sh.activeReviewGitService()
	err := sh.wb.reviewState.LoadWorktree(ctx, svc)
	sh.syncGitStatusUI("")
	return err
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
				sh.maybeLoadFactoriesAsync()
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
						sh.syncFilesAutoRefresh()
						sh.persistSidebarLayout()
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
						factoryVis := sh.factoryVisibleTracked()
						ui.Untrack(func() struct{} {
							if pane == LeftFiles {
								sh.renderFilesPanel(tokens)
							} else {
								sh.renderWorkspaceSidebarPanel(tokens, botsOn, factoryVis)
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

type sidebarSegTabSpec struct {
	a11yLabel string
	title     string
	iconName  string
	iconSize  float32
	gap       float32
	padH      float32
	matchKey  any
	itemID    string
	isActive  func() bool
	onClick   func()
}

func renderSidebarSegTab(tokens kit.Tokens, spec sidebarSegTabSpec) {
	p := tokens.Palette
	ui.ButtonBase().Role(ui.RoleTab).Label(spec.a11yLabel).OnClick(spec.onClick).Style(s.Dynamic(func() s.Attr {
		active := spec.isActive()
		fg := kit.Color(p.TextSub)
		if active {
			fg = kit.Color(p.TextMain)
		}
		attrs := []s.Attr{
			s.Position(s.Relative),
			s.Height(s.Fill),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Gap(spec.gap),
			s.Padding(0, spec.padH),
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
		icons.Render(spec.iconName, spec.iconSize)
		ui.Text(spec.title).Style(s.Dynamic(func() s.Attr {
			weight := s.Regular
			if spec.isActive() {
				weight = s.Medium
			}
			return s.Of(
				kit.ApplyUIFont(tokens.UIFont),
				s.FontSize(kit.CompactFontSize(tokens.UIFont)),
				s.FontWeight(weight),
				s.NoWrap(true),
			)
		}))
		ui.Show(spec.isActive, func() {
			ui.Box().IgnoreInput(true).Style(
				s.Position(s.Absolute),
				s.Left(0),
				s.Right(0),
				s.Bottom(0),
				s.Height(2),
				s.Radius(0),
				s.Background(kit.AccentFill(p)),
				kit.MatchedSlideFor(spec.matchKey, spec.itemID, true),
			)
		})
	})
}

func (sh *Shell) leftPaneSegTab(tokens kit.Tokens, a11yLabel, title, iconName string, target LeftPane) {
	renderSidebarSegTab(tokens, sidebarSegTabSpec{
		a11yLabel: a11yLabel,
		title:     title,
		iconName:  iconName,
		iconSize:  15,
		gap:       5,
		padH:      8,
		matchKey:  leftPaneIndicatorMatch{},
		itemID:    string(target),
		isActive:  func() bool { return sh.wb.leftPane.Get() == target },
		onClick:   func() { sh.selectLeftPane(target) },
	})
}

func (sh *Shell) resolveFilesNativePath(row files.VisibleRow) (string, bool) {
	if sh.wb == nil || sh.wb.filesModel == nil {
		return "", false
	}
	raw := strings.TrimSpace(row.FullPath)
	if raw == "" {
		return "", false
	}
	host := sh.wb.filesModel.Host()
	mapper := sh.wb.filesModel.Mapper()
	switch host.Kind {
	case workspace.HostRemote:
		return "", false
	case workspace.HostWSL:
		if mapper != nil {
			if mapped, err := mapper.ToNative(raw); err == nil && strings.TrimSpace(mapped) != "" {
				return mapped, true
			}
		}
		return "", false
	default:
		return raw, true
	}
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
			filesHost := sh.wb.filesModel.Host()
			filesMapper := sh.wb.filesModel.Mapper()
			baseDir := firstNonEmptyString(sh.wb.filesModel.Root(), sh.wb.reviewState.RepoRoot())
			sh.mu.RLock()
			openExt := sh.settings.OpenFilesExternally
			sh.mu.RUnlock()
			if openExt {
				if link, err := preview.ResolveLink(row.FullPath, baseDir, filesHost, filesMapper); err == nil {
					_ = sh.openLinkExternal(link)
					return
				}
			}
			_ = sh.OpenPreviewPathForHost(context.Background(), row.FullPath, baseDir, filesHost, filesMapper, true)
		},
		OnOpenExternal: func(row files.VisibleRow) {
			nativePath, ok := sh.resolveFilesNativePath(row)
			if !ok {
				return
			}
			_ = sh.openLinkExternal(preview.ResolvedLink{
				Raw:      row.FullPath,
				HostPath: nativePath,
			})
		},
		OnRevealInExplorer: func(row files.VisibleRow) {
			nativePath, ok := sh.resolveFilesNativePath(row)
			if !ok {
				return
			}
			_ = preview.RevealInFileManager(nativePath, row.IsDir)
		},
		OnCopyPath: func(formatted string) {
			if sh.wb.onCopyText == nil {
				sh.copyToClipboard(formatted)
			}
		},
	})
}

type workspaceSidebarSection struct {
	id       string
	flexible bool
	render   func()
}

func renderWorkspaceSections(
	sections []workspaceSidebarSection,
	botsSplit, factoriesSplit *ui.Signal[float32],
) {
	flexIdx := make([]int, 0, len(sections))
	for i := range sections {
		if sections[i].flexible {
			flexIdx = append(flexIdx, i)
		}
	}
	switch len(flexIdx) {
	case 0:
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0)).Children(func() {
			for i := range sections {
				sections[i].render()
			}
		})
	case 1:
		fi := flexIdx[0]
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0)).Children(func() {
			for i := range sections {
				if i == fi {
					ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0)).Children(sections[i].render)
				} else {
					sections[i].render()
				}
			}
		})
	case 2:
		i0, i1 := flexIdx[0], flexIdx[1]
		splitSig := botsSplit
		if sections[i0].id == "factories" {
			splitSig = factoriesSplit
		}
		renderSplit := func() {
			ui.SplitVerticalPercent(
				splitSig,
				func() {
					ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0)).Children(sections[i0].render)
				},
				func() {
					if i1 == i0+1 {
						ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0)).Children(sections[i1].render)
						return
					}
					ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0)).Children(func() {
						for k := i0 + 1; k < i1; k++ {
							sections[k].render()
						}
						ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0)).Children(sections[i1].render)
					})
				},
			).Reset(28).Limits(ui.SplitLimits{
				FirstMin:  88,
				SecondMin: 140,
			}).Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0))
		}
		if i0 == 0 && i1 == len(sections)-1 {
			renderSplit()
			return
		}
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0)).Children(func() {
			for k := 0; k < i0; k++ {
				sections[k].render()
			}
			ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0)).Children(renderSplit)
			for k := i1 + 1; k < len(sections); k++ {
				sections[k].render()
			}
		})
	default:
		ui.SplitVerticalPercent(
			botsSplit,
			func() {
				ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0)).Children(sections[0].render)
			},
			func() {
				ui.SplitVerticalPercent(
					factoriesSplit,
					func() {
						ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0)).Children(sections[1].render)
					},
					func() {
						ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0)).Children(sections[2].render)
					},
				).Reset(34).Limits(ui.SplitLimits{
					FirstMin:  88,
					SecondMin: 140,
				}).Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0))
			},
		).Reset(28).Limits(ui.SplitLimits{
			FirstMin:  88,
			SecondMin: 228,
		}).Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0))
	}
}

func (sh *Shell) renderWorkspaceSidebarPanel(tokens kit.Tokens, botsOn, factoryOn bool) {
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

		if !botsOn && !factoryOn {
			ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0)).Children(func() {
				sh.renderProjectsPanel(tokens, false)
			})
			return
		}

		ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0)).Children(func() {
			ui.Dynamic(func() {
				botsCollapsed := botsOn && sh.wb.botsCollapsed.Get()
				factoriesCollapsed := factoryOn && sh.wb.factoriesCollapsed.Get()
				projCollapsed := sh.wb.projectsState.SectionCollapsed.Get()
				botCount := 0
				if botsOn && sh.wb.ade != nil {
					if mod := sh.wb.ade.BotsModule(); mod != nil {
						botCount = len(mod.State.Bots.Get())
					}
				}
				factoryCount := 0
				if factoryOn {
					if fst := sh.ensureFactoryState(); fst != nil {
						factoryCount = len(fst.Factories.Get())
					}
				}
				ui.Untrack(func() struct{} {
					sections := make([]workspaceSidebarSection, 0, 3)
					if botsOn {
						switch {
						case botsCollapsed:
							sections = append(sections, workspaceSidebarSection{
								id:     "bots",
								render: func() { sh.renderCollapsedBotsBar(tokens) },
							})
						case botCount == 0:
							sections = append(sections, workspaceSidebarSection{
								id: "bots",
								render: func() {
									ui.Box().Style(
										s.Width(s.Fill),
										s.NoShrink(true),
										s.Padding(0, 0, 6, 0),
										s.BorderWidth(0, 0, sep, 0),
										s.BorderColor(kit.Color(p.Outline).Alpha(0.55)),
									).Children(func() {
										sh.renderBotsSidebarPanel(tokens, func() {
											sh.setBotsCollapsed(true)
										})
									})
								},
							})
						default:
							sections = append(sections, workspaceSidebarSection{
								id:       "bots",
								flexible: true,
								render:   func() { sh.renderCollapsibleBotsPane(tokens) },
							})
						}
					}
					if factoryOn {
						switch {
						case factoriesCollapsed:
							sections = append(sections, workspaceSidebarSection{
								id:     "factories",
								render: func() { sh.renderCollapsedFactoriesBar(tokens) },
							})
						case factoryCount == 0:
							sections = append(sections, workspaceSidebarSection{
								id: "factories",
								render: func() {
									ui.Box().Style(
										s.Width(s.Fill),
										s.NoShrink(true),
										s.Padding(0, 0, 6, 0),
										s.BorderWidth(0, 0, sep, 0),
										s.BorderColor(kit.Color(p.Outline).Alpha(0.55)),
									).Children(func() {
										sh.renderFactorySidebarPanel(tokens, func() {
											sh.setFactoriesCollapsed(true)
										})
									})
								},
							})
						default:
							sections = append(sections, workspaceSidebarSection{
								id:       "factories",
								flexible: true,
								render:   func() { sh.renderCollapsibleFactoriesPane(tokens) },
							})
						}
					}
					projTopPad := float32(14)
					if projCollapsed && (botsCollapsed || !botsOn) && (factoriesCollapsed || !factoryOn) {
						projTopPad = 10
					}
					if projCollapsed {
						sections = append(sections, workspaceSidebarSection{
							id: "projects",
							render: func() {
								ui.Box().Style(s.Width(s.Fill), s.NoShrink(true), s.Padding(projTopPad, 0, 0, 0)).Children(func() {
									sh.renderProjectsPanel(tokens, true)
								})
							},
						})
					} else {
						sections = append(sections, workspaceSidebarSection{
							id:       "projects",
							flexible: true,
							render: func() {
								ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0), s.Padding(projTopPad, 0, 0, 0)).Children(func() {
									sh.renderProjectsPanel(tokens, true)
								})
							},
						})
					}
					renderWorkspaceSections(sections, sh.wb.botsSplitPercent, sh.wb.factoriesSplitPercent)
					return struct{}{}
				})
			})
		})
	})
}

func (sh *Shell) renderCollapsedBotsBar(tokens kit.Tokens) {
	p := tokens.Palette
	mod := sh.ensureBotsModule()
	ui.Row().Style(
		s.Width(s.Fill),
		s.Height(36),
		s.NoShrink(true),
		s.Padding(2, 6, 2, 8),
		s.Align(s.Center),
		s.Gap(4),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(0, 0, float32(tokens.Ruler.PanelSeparatorWidth), 0),
		s.BorderColor(kit.Color(p.Outline).Alpha(0.55)),
	).Children(func() {
		ui.ButtonBase().Label("Expand Bots").Expanded(false).OnClick(func() {
			sh.setBotsCollapsed(false)
		}).Style(
			s.MinHeight(26),
			s.Align(s.Center),
			s.Gap(4),
			s.Padding(4, 6),
			s.Radius(kit.RadiusSM),
			s.Background(s.Transparent),
			s.BorderWidth(0),
			s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.05))),
			kit.FocusRingShadow(tokens),
			s.Cursor(s.CursorPointer),
		).Children(func() {
			ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
				icons.Render(icons.ChevronRight, kit.IconSizeMicro)
			})
			kit.MicroLabel(tokens, sh.tr.T(i18n.KeyBotsTitle), s.SingleLine(true)).Label("Bots")
		})
		ui.Spacer()
		if mod != nil {
			ui.Dynamic(func() {
				chiefOn := sh.mode != nil && sh.mode.Get() == ModeSplit &&
					sh.inspector != nil && sh.inspector.Get() == PaneBotHome &&
					mod.State.ChiefOfStaffOpen.Get()
				totalNeeds := 0
				for _, b := range mod.State.Bots.Get() {
					totalNeeds += b.NeedsYouCount
				}
				bg := s.Transparent
				fg := kit.Color(p.TextSub)
				if chiefOn {
					bg = kit.Color(p.TextMain).Alpha(0.10)
					fg = kit.Color(p.TextMain)
				}
				btn := ui.Row().Role(ui.RoleButton).Label("Open Chief of Staff").
					Tooltip(tokens.T(i18n.KeyBotsDigest)).Focusable().Style(
					s.MinWidth(26),
					s.Height(26),
					s.Padding(0, 5),
					s.Gap(4),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Radius(kit.RadiusSM),
					s.Background(bg),
					s.BorderWidth(0),
					s.TextColor(fg),
					s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.05)), s.TextColor(kit.Color(p.TextMain))),
					kit.FocusRingShadow(tokens),
					s.Cursor(s.CursorPointer),
					s.NoShrink(true),
				)
				btn.OnClick(func() { sh.ToggleChiefOfStaffPane() })
				btn.Children(func() {
					icons.Render(icons.Inbox, 15)
					if totalNeeds > 0 {
						kit.Badge(kit.BadgeProps{
							Tokens:  tokens,
							Text:    fmt.Sprintf("%d", totalNeeds),
							Tone:    kit.BadgeWarning,
							Tabular: true,
						})
					}
				})
			})
			kit.IconButton(kit.IconButtonProps{
				Tokens:   tokens,
				Label:    "Create new bot",
				Tooltip:  tokens.T(i18n.KeyBotsNewBot),
				Size:     kit.IconButtonCompact,
				Icon:     icons.Plus,
				IconSize: 15,
				OnClick: func() {
					mod.State.WizardOpen.Set(true)
					mod.Actions.OpenNewBotWizard()
				},
			})
		}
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
			sh.setBotsCollapsed(true)
		})
	})
}

func (sh *Shell) renderCollapsedFactoriesBar(tokens kit.Tokens) {
	p := tokens.Palette
	ui.Row().Style(
		s.Width(s.Fill),
		s.Height(36),
		s.NoShrink(true),
		s.Padding(2, 6, 2, 8),
		s.Align(s.Center),
		s.Gap(4),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(0, 0, float32(tokens.Ruler.PanelSeparatorWidth), 0),
		s.BorderColor(kit.Color(p.Outline).Alpha(0.55)),
	).Children(func() {
		ui.ButtonBase().Label(sh.T(i18n.KeyFactorySidebarLabel)).Expanded(false).OnClick(func() {
			sh.setFactoriesCollapsed(false)
		}).Style(
			s.MinHeight(26),
			s.Align(s.Center),
			s.Gap(4),
			s.Padding(4, 6),
			s.Radius(kit.RadiusSM),
			s.Background(s.Transparent),
			s.BorderWidth(0),
			s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.05))),
			kit.FocusRingShadow(tokens),
			s.Cursor(s.CursorPointer),
		).Children(func() {
			ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
				icons.Render(icons.ChevronRight, kit.IconSizeMicro)
			})
			kit.MicroLabel(tokens, sh.T(i18n.KeyFactoryTitle), s.SingleLine(true))
		})
		ui.Spacer()
		kit.IconButton(kit.IconButtonProps{
			Tokens:   tokens,
			Label:    tokens.T(i18n.KeyFactoryRefresh),
			Tooltip:  tokens.T(i18n.KeyFactoryRefresh),
			Size:     kit.IconButtonCompact,
			Icon:     icons.Refresh,
			IconSize: 14,
			OnClick: func() {
				sh.refreshFactoriesIfConnectedAsync()
			},
		})
		kit.IconButton(kit.IconButtonProps{
			Tokens:   tokens,
			Label:    tokens.T(i18n.KeyFactoryRegister),
			Tooltip:  tokens.T(i18n.KeyFactoryRegisterTitle),
			Size:     kit.IconButtonCompact,
			Icon:     icons.Plus,
			IconSize: 15,
			OnClick: func() {
				sh.openFactoryRegisterModal(nil)
			},
		})
	})
}

func (sh *Shell) renderCollapsibleFactoriesPane(tokens kit.Tokens) {
	p := tokens.Palette
	ui.Box().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinHeight(0),
		s.Padding(0, 0, 6, 0),
		s.BorderWidth(0, 0, float32(tokens.Ruler.PanelSeparatorWidth), 0),
		s.BorderColor(kit.Color(p.Outline).Alpha(0.55)),
	).Children(func() {
		sh.renderFactorySidebarPanel(tokens, func() {
			sh.setFactoriesCollapsed(true)
		})
	})
}

func (sh *Shell) renderProjectsPanel(tokens kit.Tokens, collapsible bool) {
	projects.Panel(projects.Props{
		Tokens:       tokens,
		State:        sh.wb.projectsState,
		Actions:      sh.projectsActions(),
		Title:        sh.tr.T(i18n.KeyProjectsTitle),
		Collapsible:  collapsible,
		WindowPaused: sh.windowPaused,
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

func (sh *Shell) renderReviewPane(embedded bool) {
	review.Panel(review.PanelProps{
		State:    sh.wb.reviewState,
		Label:    sh.tr.T(i18n.KeyGitReviewTitle),
		Embedded: embedded,
		OnRefresh: func(mode review.ViewMode) {
			if sh.wb == nil || sh.wb.reviewState == nil {
				return
			}
			if mode == review.ViewToolClaimedEdits {
				sh.syncReviewToolChanges(true)
				return
			}
			if mode == review.ViewWorktreeTruth {
				sh.notifyGitPollActivity()
				if root := strings.TrimSpace(sh.wb.reviewState.RepoRoot()); root != "" {
					sh.runGitRefresh(root, "", true)
				} else {
					sh.syncGitStatusUI("")
				}
			}
		},
		OnCopyPath: func(relPath string) {
			sh.copyToClipboard(relPath)
		},
		OnOpenFile: func(relPath string) {
			host, _ := sh.activeReviewGitService()
			baseRoot := sh.activeChatWorkspaceRootForReview(nil)
			_ = sh.OpenPreviewPathForHost(context.Background(), relPath, baseRoot, host, nil, true)
		},
		OnClose: func() {
			if embedded {
				sh.SetRightSidebarOpen(false)
				return
			}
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

func (sh *Shell) gitDiffSummary() (branch string, filesCount, added, deleted int) {
	if sh.wb == nil || sh.wb.reviewState == nil {
		return "", 0, 0, 0
	}
	st := sh.wb.reviewState.RepoStatus()
	branch = st.Branch
	filesCount, added, deleted = sh.wb.reviewState.WorktreeSummary()
	return branch, filesCount, added, deleted
}

func (sh *Shell) RightSidebarOpen() bool {
	return sh != nil && sh.rightBoardOpen != nil && sh.rightBoardOpen.Peek()
}

func (sh *Shell) RightPane() RightPane {
	if sh == nil || sh.wb == nil || sh.wb.rightPane == nil {
		return RightDiff
	}
	return sh.wb.rightPane.Peek()
}

func (sh *Shell) RightSidebarExpanded() bool {
	return sh != nil && sh.rightBoardExpanded != nil && sh.rightBoardExpanded.Peek()
}

func (sh *Shell) SetRightSidebarOpen(open bool) {
	if sh == nil || sh.rightBoardOpen == nil {
		return
	}
	sh.rightBoardOpen.Set(open)
	if !open {
		if sh.rightBoardExpanded != nil {
			sh.rightBoardExpanded.Set(false)
		}
		if sh.rightBoardExpandPrompt != nil {
			sh.rightBoardExpandPrompt.Set(false)
		}
		if sh.wb != nil && sh.wb.reviewState != nil && !sh.isGitReviewVisible() {
			sh.wb.reviewState.ReleaseDiffBuffers()
		}
		if sh.boardDockState != nil {
			sh.boardDockState.ReleaseIdleRuntimes()
		}
		sh.scheduleMemoryReclaim()
	}
	sh.mutateSettingsQuiet(func(s *config.Settings) {
		s.Layout.RightBoardOpen = open
	})
	if open {
		sh.activateRightPaneEffects(sh.RightPane())
	}
	sh.syncGitReviewAutoRefresh()
}

func (sh *Shell) ToggleRightSidebar() {
	if sh == nil || sh.rightBoardOpen == nil {
		return
	}
	sh.SetRightSidebarOpen(!sh.rightBoardOpen.Peek())
}

func (sh *Shell) SelectRightPane(pane RightPane) {
	if sh == nil || sh.wb == nil || sh.wb.rightPane == nil {
		return
	}
	sh.wb.rightPane.Set(pane)
	if pane != RightDiff && sh.wb.reviewState != nil && !sh.isGitReviewVisible() {
		sh.wb.reviewState.ReleaseDiffBuffers()
	}
	if pane != RightBoard && sh.boardDockState != nil {
		sh.boardDockState.ReleaseIdleRuntimes()
	}
	if sh.RightSidebarOpen() {
		sh.activateRightPaneEffects(pane)
	}
	sh.syncGitReviewAutoRefresh()
}

func (sh *Shell) OpenRightSidebar(pane RightPane) {
	if sh == nil || sh.wb == nil || sh.rightBoardOpen == nil {
		return
	}
	if sh.wb.rightPane != nil {
		sh.wb.rightPane.Set(pane)
	}
	sh.SetRightSidebarOpen(true)
}

func (sh *Shell) activateRightPaneEffects(pane RightPane) {
	switch pane {
	case RightDiff:
		if sh.wb != nil && sh.wb.reviewState != nil {
			if root := sh.wb.reviewState.RepoRoot(); root != "" {
				sh.runGitRefresh(root, "", true)
			}
			sh.syncReviewToolChanges(sh.wb.reviewState.ViewMode() == review.ViewToolClaimedEdits)
		}
	case RightBoard:
		sh.livestreamSuspended.Store(false)
		if sh.wb != nil {
			sh.wb.boardsHydrated.Store(true)
			if sh.wb.ade != nil {
				sh.wb.ade.SetBoardsActive(true)
			}
		}
		sh.refreshBoardsAsync()
		sh.refreshWarehouseAsync("")
	}
}

func (sh *Shell) SetRightBoardOpen(open bool) {
	if sh == nil || sh.rightBoardOpen == nil {
		return
	}
	if open {
		sh.OpenRightSidebar(RightBoard)
		return
	}
	sh.SetRightSidebarOpen(false)
}

func (sh *Shell) ToggleRightBoard() {
	if sh == nil || sh.rightBoardOpen == nil {
		return
	}
	if sh.RightSidebarOpen() && sh.RightPane() == RightBoard {
		sh.SetRightSidebarOpen(false)
		return
	}
	sh.OpenRightSidebar(RightBoard)
}

type rightPaneIndicatorMatch struct{}

const (
	rightSidebarMaxRatio            float32 = 0.70
	rightSidebarExpandPullThreshold float32 = 8
	rightSidebarEdgeBtnWidth        float32 = 24
	rightSidebarEdgeBtnHeight       float32 = 44
	rightSidebarSplitZoneHeight     float32 = 140
	rightSidebarSplitZoneIdleWidth  float32 = 14
	rightSidebarSplitZoneHoverWidth float32 = 34
)

func rightSidebarMaxNormalWidth(availW float32) float32 {
	if availW <= 0 {
		return 0
	}
	capW := float32(math.Round(float64(availW * rightSidebarMaxRatio)))
	minW := min(boards.MinBoardDockWidthPX, availW)
	if capW < minW {
		capW = minW
	}
	if capW > availW {
		capW = availW
	}
	return capW
}

func clampRightSidebarWidth(w, availW float32) float32 {
	if w <= 0 {
		w = boards.DefaultBoardDockWidthPX
	}
	if availW <= 0 {
		return max(w, boards.MinBoardDockWidthPX)
	}
	minW := min(boards.MinBoardDockWidthPX, availW)
	maxW := rightSidebarMaxNormalWidth(availW)
	return min(max(w, minW), maxW)
}

func (sh *Shell) renderRightSidebar(tokens kit.Tokens, hostSize ui.Reader[ui.Size]) {
	if sh == nil || sh.wb == nil || sh.rightBoardOpen == nil {
		return
	}
	if sh.rightBoardOpen.Peek() && sh.RightPane() == RightBoard && sh.wb.boardsHydrated.CompareAndSwap(false, true) {
		if sh.wb.ade != nil {
			sh.wb.ade.SetBoardsActive(true)
		}
		sh.refreshBoardsAsync()
		sh.refreshWarehouseAsync("")
	}
	p := tokens.Palette
	r := tokens.Ruler
	sep := float32(r.PanelSeparatorWidth)
	if sep <= 0 {
		sep = 1
	}

	ui.Show(sh.rightBoardOpen, func() {
		var dragging bool
		var startScreenX float32
		var startWidth float32
		dividerHovered := ui.NewSignal(false)
		splitZoneHovered := ui.NewSignal(false)
		draggingSig := ui.NewSignal(false)

		isExpanded := ui.NewMemo(func() bool {
			return sh.rightBoardExpanded != nil && sh.rightBoardExpanded.Get()
		})
		notExpanded := ui.NewMemo(func() bool {
			return !isExpanded.Get()
		})
		showExpandBtn := ui.NewMemo(func() bool {
			if isExpanded.Get() || sh.rightBoardExpandPrompt == nil || !sh.rightBoardExpandPrompt.Get() {
				return false
			}
			availW := float32(0)
			if hostSize != nil {
				availW = hostSize.Get().Width
			}
			if availW <= 0 {
				return false
			}
			maxW := rightSidebarMaxNormalWidth(availW)
			if maxW >= availW-4 {
				return false
			}
			curW := boards.DefaultBoardDockWidthPX
			if sh.rightBoardWidth != nil {
				curW = clampRightSidebarWidth(sh.rightBoardWidth.Get(), availW)
			}
			return curW >= maxW-2
		})

		availWidthPeek := func() float32 {
			if hostSize == nil {
				return 0
			}
			return hostSize.Peek().Width
		}

		ui.Row().Role(ui.RoleRegion).Label(sh.T(i18n.KeyShellRightSidebar)).Style(
			s.Dynamic(func() s.Attr {
				if isExpanded.Get() {
					return s.Of(
						s.Position(s.Absolute),
						s.Top(0),
						s.Bottom(0),
						s.Left(0),
						s.Right(0),
						s.ZIndex(36),
					)
				}
				availW := float32(0)
				if hostSize != nil {
					availW = hostSize.Get().Width
				}
				w := boards.DefaultBoardDockWidthPX
				if sh.rightBoardWidth != nil {
					w = clampRightSidebarWidth(sh.rightBoardWidth.Get(), availW)
				}
				return s.Of(
					s.Position(s.Relative),
					s.Width(w),
					s.NoShrink(true),
					s.ZIndex(12),
				)
			}),
			s.Height(s.Fill),
			s.MinHeight(0),
			s.Background(kit.ChatCanvas(p)),
			s.Overflow(s.Visible),
		).Children(func() {
			dividerHost := ui.Box().Style(
				s.Dynamic(func() s.Attr {
					col := p.Outline
					if dividerHovered.Get() || draggingSig.Get() || splitZoneHovered.Get() {
						col = p.UIAccentFill()
					}
					return s.BorderColor(kit.Color(col))
				}),
				s.Position(s.Relative),
				s.ZIndex(8),
				s.Width(sep),
				s.Height(s.Fill),
				s.NoShrink(true),
				s.BorderWidth(0, 0, 0, sep),
				s.Overflow(s.Visible),
			)
			dividerSize := dividerHost.Size()
			edgePillStyle := func() s.Attr {
				return s.Of(
					s.Width(rightSidebarEdgeBtnWidth),
					s.Height(rightSidebarEdgeBtnHeight),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Radius(kit.RadiusMD),
					s.Background(kit.ChatSurface(p)),
					s.TextColor(kit.Color(p.TextMain)),
					s.BorderWidth(sep),
					s.BorderColor(kit.PopoverBorder(p)),
					kit.PopoverShadow(p),
					s.Cursor(s.CursorPointer),
					s.Hover(
						s.Background(kit.ChatSurfaceHover(p)),
						s.BorderColor(kit.AccentFill(p)),
					),
					s.Pressed(s.Scale(0.96)),
				)
			}

			dividerHost.Children(func() {
				ui.Show(notExpanded, func() {
					grip := ui.Box().Role(ui.RoleSplitter).Label("Resize right sidebar").Style(
						s.Position(s.Absolute),
						s.Top(0),
						s.Bottom(0),
						s.Left(-4),
						s.Width(9),
						s.ZIndex(2),
						s.Cursor(s.CursorResizeEW),
					)
					grip.OnHover(func(in bool) { dividerHovered.Set(in) })
					grip.OnPointer(func(ev ui.PointerEvent) {
						switch ev.Kind {
						case ui.PointerPress:
							if ev.Button != 0 {
								return
							}
							if ev.Clicks == 2 {
								if sh.rightBoardExpandPrompt != nil {
									sh.rightBoardExpandPrompt.Set(false)
								}
								sh.persistRightSidebarWidth(boards.DefaultBoardDockWidthPX, availWidthPeek())
								return
							}
							dragging = true
							draggingSig.Set(true)
							startScreenX = ev.Window.X
							startWidth = clampRightSidebarWidth(sh.rightBoardWidth.Peek(), availWidthPeek())
						case ui.PointerMove:
							if !dragging || sh.rightBoardWidth == nil {
								return
							}
							availW := availWidthPeek()
							desired := startWidth + (startScreenX - ev.Window.X)
							sh.rightBoardWidth.Set(clampRightSidebarWidth(desired, availW))
							if sh.rightBoardExpandPrompt != nil && availW > 0 {
								maxW := rightSidebarMaxNormalWidth(availW)
								if desired >= maxW+rightSidebarExpandPullThreshold {
									sh.rightBoardExpandPrompt.Set(true)
								} else if desired < maxW-4 {
									sh.rightBoardExpandPrompt.Set(false)
								}
							}
						case ui.PointerRelease, ui.PointerCancel:
							if dragging {
								dragging = false
								draggingSig.Set(false)
								sh.persistRightSidebarWidth(sh.rightBoardWidth.Peek(), availWidthPeek())
							}
						}
					})
				})

				ui.Show(showExpandBtn, func() {
					expandLabel := sh.T(i18n.KeyShellRightSidebarExpandFull)
					btn := ui.Box().Role(ui.RoleButton).Label(expandLabel).Tooltip(expandLabel).Style(
						s.Dynamic(func() s.Attr {
							top := max((dividerSize.Get().Height-rightSidebarEdgeBtnHeight)/2, 0)
							return s.Top(top)
						}),
						s.Position(s.Absolute),
						s.Left(-(rightSidebarEdgeBtnWidth-sep)/2),
						s.ZIndex(6),
						edgePillStyle(),
					)
					btn.OnClick(func() {
						dividerHovered.Set(false)
						splitZoneHovered.Set(false)
						if sh.rightBoardExpandPrompt != nil {
							sh.rightBoardExpandPrompt.Set(false)
						}
						if sh.rightBoardExpanded != nil {
							sh.rightBoardExpanded.Set(true)
						}
					})
					btn.Children(func() {
						icons.Render(icons.ChevronLeft, 14)
					})
				})

				ui.Show(isExpanded, func() {
					splitLabel := sh.T(i18n.KeyShellRightSidebarSplitBack)
					zone := ui.Box().Label("Right sidebar split edge").Style(
						s.Dynamic(func() s.Attr {
							h := dividerSize.Get().Height
							zoneH := rightSidebarSplitZoneHeight
							if h > 0 && h < zoneH {
								zoneH = h
							}
							top := max((h-zoneH)/2, 0)
							w := rightSidebarSplitZoneIdleWidth
							if splitZoneHovered.Get() {
								w = rightSidebarSplitZoneHoverWidth
							}
							return s.Of(s.Top(top), s.Height(zoneH), s.Width(w))
						}),
						s.Position(s.Absolute),
						s.Left(0),
						s.ZIndex(6),
						s.Align(s.Start),
						s.Justify(s.Center),
						s.Padding(0, 0, 0, 3),
						s.Background(s.Transparent),
					)
					zone.OnHover(func(in bool) { splitZoneHovered.Set(in) })
					zone.Children(func() {
						ui.Show(splitZoneHovered, func() {
							btn := ui.Box().Role(ui.RoleButton).Label(splitLabel).Tooltip(splitLabel).Style(
								edgePillStyle(),
							)
							btn.OnClick(func() {
								splitZoneHovered.Set(false)
								if sh.rightBoardExpandPrompt != nil {
									sh.rightBoardExpandPrompt.Set(false)
								}
								if sh.rightBoardExpanded != nil {
									sh.rightBoardExpanded.Set(false)
								}
								availW := availWidthPeek()
								targetW := rightSidebarMaxNormalWidth(availW)
								if targetW <= 0 {
									targetW = boards.DefaultBoardDockWidthPX
								}
								sh.persistRightSidebarWidth(targetW, availW)
							})
							btn.Children(func() {
								icons.Render(icons.Split, 14)
							})
						}, func() {
							ui.Box().Style(
								s.Width(2),
								s.Height(28),
								s.Radius(1),
								s.Background(kit.Color(p.Outline)),
							)
						})
					})
				})
			})

			ui.Column().Style(
				s.Grow(1),
				s.MinWidth(0),
				s.Height(s.Fill),
				s.MinHeight(0),
				s.Overflow(s.Clip),
			).Children(func() {
				ui.Row().Style(
					s.Width(s.Fill),
					s.Height(kit.HeaderHeight(r)),
					s.NoShrink(true),
					s.Align(s.Center),
					s.Gap(4),
					s.Padding(0, 8),
					s.Background(kit.ChatCanvas(p)),
					s.BorderWidth(0, 0, sep, 0),
					s.BorderColor(kit.Color(p.Outline)),
				).Children(func() {
					ui.Row().Role(ui.RoleTabList).Label("Right sidebar views").Style(
						s.Height(s.Fill),
						s.Align(s.Center),
						s.Gap(2),
						s.NoShrink(true),
					).Children(func() {
						sh.rightPaneSegTab(tokens, "Right Sidebar Diff", sh.T(i18n.KeyShellRightTabDiff), icons.GitDiff, RightDiff)
						sh.rightPaneSegTab(tokens, "Right Sidebar Board", sh.T(i18n.KeyShellRightTabBoard), icons.Pin, RightBoard)
						sh.rightPaneSegTab(tokens, "Right Sidebar Subagent", sh.T(i18n.KeyShellRightTabSubagent), icons.Agent, RightSubagent)
						sh.rightSwarmTabIfActive(tokens)
					})
					ui.Spacer()
					kit.IconButton(kit.IconButtonProps{
						Tokens:   tokens,
						Label:    "Close right sidebar",
						Tooltip:  sh.T(i18n.KeyCommonClose),
						Size:     kit.IconButtonStandard,
						Icon:     icons.Close,
						IconSize: kit.IconSizeControl,
						HoverBg:  p.UIChatSurfaceHover(),
						OnClick: func() {
							sh.SetRightSidebarOpen(false)
						},
					})
				})

				ui.Box().Style(
					s.Grow(1),
					s.Width(s.Fill),
					s.MinHeight(0),
					s.Overflow(s.Clip),
				).Children(func() {
					ui.Dynamic(func() {
						pane := sh.wb.rightPane.Get()
						ui.Untrack(func() struct{} {
							switch pane {
							case RightBoard:
								sh.renderEmbeddedBoardPane(tokens)
							case RightSubagent:
								sh.renderSubagentSidebarPane(tokens)
							case RightSwarm:
								sh.renderSwarmSidebarPane(tokens)
							default:
								sh.renderReviewPane(true)
							}
							return struct{}{}
						})
					})
				})
			})
		})
	})
}

func (sh *Shell) persistRightSidebarWidth(width, availW float32) {
	clamped := clampRightSidebarWidth(width, availW)
	if sh.rightBoardWidth != nil {
		sh.rightBoardWidth.Set(clamped)
	}
	sh.mutateSettingsQuiet(func(s *config.Settings) {
		s.Layout.RightBoardWidth = int(clamped)
	})
}

func (sh *Shell) rightPaneSegTab(tokens kit.Tokens, a11yLabel, title, iconName string, target RightPane) {
	renderSidebarSegTab(tokens, sidebarSegTabSpec{
		a11yLabel: a11yLabel,
		title:     title,
		iconName:  iconName,
		iconSize:  14,
		gap:       4,
		padH:      7,
		matchKey:  rightPaneIndicatorMatch{},
		itemID:    string(target),
		isActive:  func() bool { return sh.wb.rightPane.Get() == target },
		onClick:   func() { sh.SelectRightPane(target) },
	})
}

func (sh *Shell) renderEmbeddedBoardPane(tokens kit.Tokens) {
	boards.RenderBoardPanel(boards.BoardDockProps{
		Tokens:         tokens,
		State:          sh.boardDockState,
		Open:           sh.rightBoardOpen,
		Boards:         sh.boardsSig,
		FeedStates:     sh.feedStatesSig,
		Warehouse:      sh.warehouseSig,
		RemoteChannels: sh.remoteChannelsSig,
		RemoteWatches:  sh.boardRemoteWatchesSig,
		ToolHandler:    sh.openUIToolHandler(),
		LivePolicy:     sh.liveUIPolicySignal(),
		WindowPaused:   sh.isWindowPaused(),
		PostUI:         sh.postUI,
		OnBoardVisibleChange: func(board bothome.BoardRecord, visible bool) {
			sh.syncBoardFeedLeasesAsync(board, visible)
		},
		OnFeedToggle: func(board bothome.BoardRecord, start bool) {
			sh.toggleBoardFeedsAsync(board, start)
		},
		OnEditInCanvas: func(board bothome.BoardRecord) {
			sh.editBoardInCanvas(board)
		},
		OnUnpin: func(boardID string) {
			sh.unpinBoardAsync(boardID)
		},
		OnBoardAction: func(board bothome.BoardRecord, ev openui.ActionEvent) {
			sh.handleBoardOpenUIAction(board, ev)
		},
		OnBoardEdit: func(boardID, fieldKey string, value any, expectedRev int64) {
			sh.editBoardStateAsync(boardID, fieldKey, value, expectedRev)
		},
		OnRemoteSyncStart: func(board bothome.BoardRecord, channelID, externalThreadID string) {
			sh.startBoardRemoteSyncAsync(board, channelID, externalThreadID)
		},
		OnRemoteSyncStop: func(board bothome.BoardRecord, watchID, channelID string) {
			sh.stopBoardRemoteSyncAsync(board, watchID, channelID)
		},
		OnOpenWarehouse: func(templateID string, pinDirectly bool) {
			sh.openWarehouseTemplate(templateID, "", "", pinDirectly)
		},
		OnSaveWarehouse: func(id, name, desc string, tags []string, openuiSource string) {
			sh.saveWarehouseTemplateAsync("", "", id, name, desc, tags, openuiSource)
		},
		OnDeleteWarehouse: func(templateID string) {
			sh.deleteWarehouseTemplateAsync(templateID)
		},
	})
}

type rightSwarmTabState struct {
	visible bool
	title   string
}

type subagentSidebarContext struct {
	chatSess  *chatui.SessionState
	sessionID string
	paneID    string
}

type subagentSidebarTarget struct {
	chatSess   *chatui.SessionState
	sessionID  string
	paneID     string
	swarmState *swarmui.PanelState
}

func (sh *Shell) activeSidebarSwarmContext() subagentSidebarContext {
	if sh.activeChatTab != nil {
		_ = sh.activeChatTab.Get()
	}
	if sh.activeTabRev != nil {
		_ = sh.activeTabRev.Get()
	}
	var sess *chatui.SessionState
	var paneID string
	ui.Untrack(func() struct{} {
		sess, paneID = sh.activeSwarmContext()
		return struct{}{}
	})
	if sess != nil {
		return subagentSidebarContext{chatSess: sess, sessionID: sess.SessionID}
	}
	return subagentSidebarContext{paneID: paneID}
}

func (sh *Shell) swarmStateForSidebarContext(ctx subagentSidebarContext) *swarmui.PanelState {
	if sh.swarmHintRev != nil {
		_ = sh.swarmHintRev.Get()
	}
	if ctx.chatSess != nil {
		agentRaw := ""
		if ctx.chatSess.AgentID != nil {
			agentRaw = ctx.chatSess.AgentID.Get()
		}
		if sh.isChatAgentAntigravity(ctx.chatSess, agentRaw) {
			return sh.swarmStateIfExists(ctx.sessionID)
		}
		return nil
	}
	if ctx.paneID != "" {
		return sh.swarmStateIfExists(paneSwarmKey(ctx.paneID))
	}
	return nil
}

func (sh *Shell) rightSwarmTabIfActive(tokens kit.Tokens) {
	ctxMemo := ui.NewMemo(sh.activeSidebarSwarmContext)
	ui.Watch(ctxMemo.Get, func(cur, _ subagentSidebarContext) {
		if cur.chatSess != nil {
			sh.ensureSwarmWatchIfAntigravity(cur.sessionID)
		} else if cur.paneID != "" {
			sh.ensurePaneSwarmDiscoveryAsync(cur.paneID)
		}
	})
	tabState := ui.NewMemo(func() rightSwarmTabState {
		st := sh.swarmStateForSidebarContext(ctxMemo.Get())
		if st != nil && st.Snapshot != nil {
			snap := st.Snapshot.Get()
			if snap.HasSwarm {
				title := sh.T(i18n.KeyChatSwarmTitle)
				if snap.ActiveCount > 0 {
					title = fmt.Sprintf("%s %d", title, snap.ActiveCount)
				}
				return rightSwarmTabState{visible: true, title: title}
			}
		}
		return rightSwarmTabState{}
	})
	ui.Dynamic(func() {
		state := tabState.Get()
		if !state.visible {
			return
		}
		ui.Untrack(func() struct{} {
			sh.rightPaneSegTab(tokens, "Right Sidebar Swarm", state.title, icons.SwarmView, RightSwarm)
			return struct{}{}
		})
	})
}

func (sh *Shell) renderSubagentSidebarPane(tokens kit.Tokens) {
	ctxMemo := ui.NewMemo(sh.activeSidebarSwarmContext)
	ui.Dynamic(func() {
		ctx := ctxMemo.Get()
		ui.Untrack(func() struct{} {
			if ctx.chatSess != nil {
				chatui.RenderSubagentPanel(chatui.SubagentPanelProps{
					Tokens:  tokens,
					State:   ctx.chatSess,
					Actions: sh.chatActionsFor(ctx.chatSess, ""),
				})
				return struct{}{}
			}
			chatui.RenderSubagentPanel(chatui.SubagentPanelProps{
				Tokens: tokens,
				State:  nil,
			})
			return struct{}{}
		})
	})
}

func (sh *Shell) renderSwarmSidebarPane(tokens kit.Tokens) {
	ctxMemo := ui.NewMemo(sh.activeSidebarSwarmContext)
	targetMemo := ui.NewMemo(func() subagentSidebarTarget {
		ctx := ctxMemo.Get()
		st := sh.swarmStateForSidebarContext(ctx)
		var activeSwarm *swarmui.PanelState
		if st != nil && st.Snapshot != nil && st.Snapshot.Get().HasSwarm {
			activeSwarm = st
		}
		if ctx.chatSess != nil {
			return subagentSidebarTarget{
				chatSess:   ctx.chatSess,
				sessionID:  ctx.sessionID,
				swarmState: activeSwarm,
			}
		}
		if ctx.paneID != "" && activeSwarm != nil {
			return subagentSidebarTarget{
				paneID:     ctx.paneID,
				swarmState: activeSwarm,
			}
		}
		return subagentSidebarTarget{}
	})
	ui.Dynamic(func() {
		target := targetMemo.Get()
		ui.Untrack(func() struct{} {
			if target.chatSess != nil && target.swarmState != nil {
				swarmui.RenderPanel(swarmui.PanelProps{
					Tokens:  tokens,
					State:   target.swarmState,
					Actions: sh.swarmPanelActions(target.sessionID, target.chatSess),
				})
				return struct{}{}
			}
			if target.paneID != "" && target.swarmState != nil {
				swarmui.RenderPanel(swarmui.PanelProps{
					Tokens:  tokens,
					State:   target.swarmState,
					Actions: sh.paneSwarmPanelActions(target.paneID),
				})
				return struct{}{}
			}
			if target.chatSess != nil {
				chatui.RenderSubagentPanel(chatui.SubagentPanelProps{
					Tokens:  tokens,
					State:   target.chatSess,
					Actions: sh.chatActionsFor(target.chatSess, ""),
				})
				return struct{}{}
			}
			chatui.RenderSubagentPanel(chatui.SubagentPanelProps{
				Tokens: tokens,
				State:  nil,
			})
			return struct{}{}
		})
	})
}

func (sh *Shell) warehouseDialogContext() (string, string) {
	botID, sessID := "", ""
	if sh.warehouseDialogBotID != nil {
		botID = sh.warehouseDialogBotID.Peek()
	}
	if sh.warehouseDialogSessionID != nil {
		sessID = sh.warehouseDialogSessionID.Peek()
	}
	return botID, sessID
}

func (sh *Shell) renderWarehouseDialogsOverlay(tokens kit.Tokens) {
	if sh == nil {
		return
	}
	if sh.warehouseDialogOpen != nil {
		boards.RenderWarehousePickerDialog(boards.WarehousePickerProps{
			Tokens:    tokens,
			Open:      sh.warehouseDialogOpen,
			Templates: sh.warehouseSig,
			OnOpenCanvas: func(templateID string) {
				botID, sessID := sh.warehouseDialogContext()
				sh.openWarehouseTemplate(templateID, botID, sessID, false)
			},
			OnPinBoard: func(templateID string) {
				botID, sessID := sh.warehouseDialogContext()
				sh.openWarehouseTemplate(templateID, botID, sessID, true)
			},
			OnDelete: func(templateID string) {
				sh.deleteWarehouseTemplateAsync(templateID)
			},
		})
	}
	if sh.saveWarehouseOpen != nil {
		boards.RenderSaveWarehouseDialog(boards.SaveWarehouseProps{
			Tokens: tokens,
			Open:   sh.saveWarehouseOpen,
			Draft:  sh.saveWarehouseDraft,
			OnSubmit: func(id, name, desc string, tags []string, openuiSource string) {
				botID, sessID := sh.warehouseDialogContext()
				sh.saveWarehouseTemplateAsync(botID, sessID, id, name, desc, tags, openuiSource)
			},
		})
	}
}

const maxPendingSurfaceUIUpdates = 128

func (sh *Shell) surfaceRPCCtx(timeout time.Duration) (context.Context, context.CancelFunc) {
	parent := context.Background()
	if sh != nil && sh.lifeCtx != nil {
		parent = sh.lifeCtx
	}
	return context.WithTimeout(parent, timeout)
}

func (sh *Shell) hasSurfaceDaemon() bool {
	if sh == nil || sh.closed.Load() || sh.wb == nil || sh.wb.ade == nil {
		return false
	}
	return sh.wb.ade.DaemonConnected() ||
		sh.wb.ade.cfg.DaemonDialer != nil ||
		sh.wb.ade.cfg.DaemonSpawner != nil ||
		(sh.usesLiveLocalWorkspace() && sh.BotsEnabled())
}

func (sh *Shell) clearPendingSurfaceUI() {
	if sh == nil {
		return
	}
	sh.pendingSurfaceMu.Lock()
	sh.pendingBoards = nil
	sh.hasPendingBoards = false
	sh.pendingWarehouse = nil
	sh.hasPendingWarehouse = false
	sh.hasPendingLivePolicy = false
	sh.hasPendingWindowPaused = false
	clear(sh.pendingSurfaceFns)
	sh.pendingSurfaceFns = nil
	sh.pendingSurfaceMu.Unlock()
}

func (sh *Shell) flushPendingSurfaceUI() {
	if sh == nil || sh.closed.Load() {
		sh.clearPendingSurfaceUI()
		return
	}
	sh.pendingSurfaceMu.Lock()
	boardsList, hasBoards := sh.pendingBoards, sh.hasPendingBoards
	boardsSeq, boardsGen := sh.pendingBoardsSeq, sh.pendingBoardsGen
	whList, hasWH := sh.pendingWarehouse, sh.hasPendingWarehouse
	whSeq, whGen := sh.pendingWarehouseSeq, sh.pendingWarehouseGen
	pol, hasPol, polSeq := sh.pendingLivePolicy, sh.hasPendingLivePolicy, sh.pendingLivePolicySeq
	winPaused, hasWinPaused := sh.pendingWindowPaused, sh.hasPendingWindowPaused
	fns := sh.pendingSurfaceFns
	sh.pendingBoards = nil
	sh.hasPendingBoards = false
	sh.pendingWarehouse = nil
	sh.hasPendingWarehouse = false
	sh.hasPendingLivePolicy = false
	sh.hasPendingWindowPaused = false
	sh.pendingSurfaceFns = nil
	sh.pendingSurfaceMu.Unlock()

	if hasWinPaused && sh.windowPaused != nil && !sh.closed.Load() {
		sh.applyWindowPausedUI(winPaused)
	}
	if hasPol && sh.liveUIPolicy != nil && !sh.closed.Load() && sh.livePolicySeq.Load() == polSeq {
		sh.liveUIPolicy.Set(pol)
	}
	if hasBoards && sh.boardsSig != nil && !sh.closed.Load() && !sh.livestreamSuspended.Load() &&
		sh.surfaceDeactGen.Load() == boardsGen && sh.boardsSyncSeq.Load() == boardsSeq {
		sh.boardsSig.Set(boardsList)
		if sh.boardDockState != nil && len(boardsList) > 0 {
			sh.boardDockState.ApplyPendingScroll()
		}
	}
	if hasWH && sh.warehouseSig != nil && !sh.closed.Load() && !sh.livestreamSuspended.Load() &&
		sh.surfaceDeactGen.Load() == whGen && sh.warehouseSyncSeq.Load() == whSeq {
		sh.warehouseSig.Set(whList)
	}
	for _, fn := range fns {
		if sh.closed.Load() {
			return
		}
		if fn != nil {
			fn()
		}
	}
}

func (sh *Shell) postSurfaceUI(fn func()) {
	if sh == nil || fn == nil || sh.closed.Load() {
		return
	}
	wrapped := func() {
		if !sh.closed.Load() {
			fn()
		}
	}
	if sh.uiCtx.Post(wrapped) {
		return
	}
	sh.pendingSurfaceMu.Lock()
	if !sh.closed.Load() {
		if len(sh.pendingSurfaceFns) >= maxPendingSurfaceUIUpdates {
			copy(sh.pendingSurfaceFns, sh.pendingSurfaceFns[1:])
			sh.pendingSurfaceFns[len(sh.pendingSurfaceFns)-1] = wrapped
		} else {
			sh.pendingSurfaceFns = append(sh.pendingSurfaceFns, wrapped)
		}
	}
	sh.pendingSurfaceMu.Unlock()
	sh.uiCtx.Post(sh.flushPendingSurfaceUI)
}

func (sh *Shell) postSurfaceUIForGen(expectedDeactGen uint64, fn func()) {
	if sh == nil || fn == nil || sh.closed.Load() || sh.surfaceDeactGen.Load() != expectedDeactGen {
		return
	}
	sh.postSurfaceUI(func() {
		if sh.surfaceDeactGen.Load() != expectedDeactGen {
			return
		}
		fn()
	})
}

func (sh *Shell) postLivePolicyUI(policy openui.LivePolicy) {
	if sh == nil || sh.closed.Load() || sh.liveUIPolicy == nil {
		return
	}
	seq := sh.livePolicySeq.Add(1)
	if sh.uiCtx.Post(func() {
		if !sh.closed.Load() && sh.liveUIPolicy != nil && sh.livePolicySeq.Load() == seq {
			sh.liveUIPolicy.Set(policy)
		}
	}) {
		return
	}
	sh.pendingSurfaceMu.Lock()
	if !sh.closed.Load() && (!sh.hasPendingLivePolicy || seq >= sh.pendingLivePolicySeq) {
		sh.pendingLivePolicy = policy
		sh.pendingLivePolicySeq = seq
		sh.hasPendingLivePolicy = true
	}
	sh.pendingSurfaceMu.Unlock()
	sh.uiCtx.Post(sh.flushPendingSurfaceUI)
}

func (sh *Shell) applyWindowPausedUI(paused bool) {
	sh.windowPausedAtomic.Store(paused)
	sh.windowPaused.Set(paused)
	if paused {
		sh.scheduleBackgroundMemoryReclaim()
		return
	}
	sh.nudgeForegroundPollers()
	if sh.factoryRefreshDirty.Swap(false) && sh.isFactorySurfaceVisible() {
		sh.refreshFactoriesIfConnectedAsync()
	}
}

func (sh *Shell) postWindowPausedUI(paused bool) {
	if sh == nil || sh.closed.Load() || sh.windowPaused == nil {
		return
	}
	sh.windowPausedAtomic.Store(paused)
	if !paused {
		sh.nudgeForegroundPollers()
	}
	if sh.uiCtx.Post(func() {
		if !sh.closed.Load() && sh.windowPaused != nil {
			sh.applyWindowPausedUI(paused)
		}
	}) {
		return
	}
	sh.pendingSurfaceMu.Lock()
	if !sh.closed.Load() {
		sh.pendingWindowPaused = paused
		sh.hasPendingWindowPaused = true
	}
	sh.pendingSurfaceMu.Unlock()
	sh.uiCtx.Post(sh.flushPendingSurfaceUI)
}

func (sh *Shell) postBoardsSnapshotUI(list []bothome.BoardRecord, expectedSeq, expectedDeactGen uint64) {
	if sh == nil || sh.closed.Load() || sh.boardsSig == nil || sh.livestreamSuspended.Load() {
		return
	}
	if sh.surfaceDeactGen.Load() != expectedDeactGen || sh.boardsSyncSeq.Load() != expectedSeq {
		return
	}
	cloned := slices.Clone(list)
	if sh.uiCtx.Post(func() {
		if !sh.closed.Load() && sh.boardsSig != nil && !sh.livestreamSuspended.Load() &&
			sh.surfaceDeactGen.Load() == expectedDeactGen && sh.boardsSyncSeq.Load() == expectedSeq {
			sh.boardsSig.Set(cloned)
			if sh.boardDockState != nil && len(cloned) > 0 {
				sh.boardDockState.ApplyPendingScroll()
			}
		}
	}) {
		return
	}
	sh.pendingSurfaceMu.Lock()
	if !sh.closed.Load() && !sh.livestreamSuspended.Load() &&
		sh.surfaceDeactGen.Load() == expectedDeactGen && sh.boardsSyncSeq.Load() == expectedSeq &&
		(!sh.hasPendingBoards || expectedDeactGen > sh.pendingBoardsGen ||
			(expectedDeactGen == sh.pendingBoardsGen && expectedSeq >= sh.pendingBoardsSeq)) {
		sh.pendingBoards = cloned
		sh.pendingBoardsSeq = expectedSeq
		sh.pendingBoardsGen = expectedDeactGen
		sh.hasPendingBoards = true
	}
	sh.pendingSurfaceMu.Unlock()
	sh.uiCtx.Post(sh.flushPendingSurfaceUI)
}

func (sh *Shell) postWarehouseSnapshotUI(list []bothome.WarehouseSummary, expectedSeq, expectedDeactGen uint64) {
	if sh == nil || sh.closed.Load() || sh.warehouseSig == nil || sh.livestreamSuspended.Load() {
		return
	}
	if sh.surfaceDeactGen.Load() != expectedDeactGen || sh.warehouseSyncSeq.Load() != expectedSeq {
		return
	}
	cloned := slices.Clone(list)
	if sh.uiCtx.Post(func() {
		if !sh.closed.Load() && sh.warehouseSig != nil && !sh.livestreamSuspended.Load() &&
			sh.surfaceDeactGen.Load() == expectedDeactGen && sh.warehouseSyncSeq.Load() == expectedSeq {
			sh.warehouseSig.Set(cloned)
		}
	}) {
		return
	}
	sh.pendingSurfaceMu.Lock()
	if !sh.closed.Load() && !sh.livestreamSuspended.Load() &&
		sh.surfaceDeactGen.Load() == expectedDeactGen && sh.warehouseSyncSeq.Load() == expectedSeq &&
		(!sh.hasPendingWarehouse || expectedDeactGen > sh.pendingWarehouseGen ||
			(expectedDeactGen == sh.pendingWarehouseGen && expectedSeq >= sh.pendingWarehouseSeq)) {
		sh.pendingWarehouse = cloned
		sh.pendingWarehouseSeq = expectedSeq
		sh.pendingWarehouseGen = expectedDeactGen
		sh.hasPendingWarehouse = true
	}
	sh.pendingSurfaceMu.Unlock()
	sh.uiCtx.Post(sh.flushPendingSurfaceUI)
}

func (sh *Shell) refreshBoardsAndWarehouseOnConnect(client *ipc.Client) {
	if sh == nil || client == nil || client.Closed() || sh.closed.Load() {
		return
	}
	deactGen := sh.surfaceDeactGen.Load()
	if sh.livestreamSuspended.Load() {
		return
	}
	if sh.wb != nil {
		sh.wb.boardsHydrated.Store(true)
	}
	rpcCli := NewBotUIRPCClient(client)
	boardSeq := sh.boardsSyncSeq.Add(1)
	whSeq := sh.warehouseSyncSeq.Add(1)
	go func() {
		if sh.closed.Load() || sh.livestreamSuspended.Load() || sh.surfaceDeactGen.Load() != deactGen {
			return
		}
		ctx, cancel := sh.surfaceRPCCtx(8 * time.Second)
		defer cancel()
		if list, err := rpcCli.ListBoards(ctx); err == nil {
			sh.postBoardsSnapshotUI(list, boardSeq, deactGen)
			sh.postUI(func() {
				if !sh.closed.Load() && sh.boardDockState != nil &&
					!sh.livestreamSuspended.Load() && sh.surfaceDeactGen.Load() == deactGen &&
					sh.RightSidebarOpen() && sh.RightPane() == RightBoard {
					sh.boardDockState.ReacquireVisibleFeedLeases()
				}
			})
		}
		if tpls, err := rpcCli.ListWarehouse(ctx, "", "", ""); err == nil {
			sh.postWarehouseSnapshotUI(tpls, whSeq, deactGen)
		}
	}()
}

func (sh *Shell) refreshBoardsAsync() {
	if sh == nil || sh.closed.Load() || sh.boardsSig == nil {
		return
	}
	deactGen := sh.surfaceDeactGen.Load()
	if sh.livestreamSuspended.Load() {
		return
	}
	sh.refreshBoardsForGenAsync(deactGen)
}

func (sh *Shell) refreshBoardsForGenAsync(deactGen uint64) {
	if sh == nil || sh.closed.Load() || sh.boardsSig == nil ||
		sh.livestreamSuspended.Load() || sh.surfaceDeactGen.Load() != deactGen {
		return
	}
	seq := sh.boardsSyncSeq.Add(1)
	var client *ipc.Client
	if sh.wb != nil && sh.wb.ade != nil {
		client = sh.wb.ade.DaemonClient()
	}
	dataDir := resolveDataDir(sh.cfg.DataDir)
	go func() {
		if sh.closed.Load() || sh.livestreamSuspended.Load() || sh.surfaceDeactGen.Load() != deactGen {
			return
		}
		var list []bothome.BoardRecord
		var err error
		if client != nil && !client.Closed() {
			ctx, cancel := sh.surfaceRPCCtx(8 * time.Second)
			list, err = NewBotUIRPCClient(client).ListBoards(ctx)
			cancel()
		} else if dataDir != "" {
			list, err = bothome.LoadBoards(dataDir)
		} else {
			return
		}
		if err != nil {
			return
		}
		sh.postBoardsSnapshotUI(list, seq, deactGen)
	}()
}

func (sh *Shell) refreshWarehouseAsync(botID string) {
	if sh == nil || sh.closed.Load() || sh.warehouseSig == nil {
		return
	}
	deactGen := sh.surfaceDeactGen.Load()
	if sh.livestreamSuspended.Load() {
		return
	}
	cleanBot := strings.TrimSpace(botID)
	botHome := ""
	if cleanBot != "" {
		botHome = sh.botFolderForID(cleanBot)
	}
	sh.refreshWarehouseForGenAsync(cleanBot, botHome, deactGen)
}

func (sh *Shell) refreshWarehouseForGenAsync(botID, botHome string, deactGen uint64) {
	if sh == nil || sh.closed.Load() || sh.warehouseSig == nil ||
		sh.livestreamSuspended.Load() || sh.surfaceDeactGen.Load() != deactGen {
		return
	}
	seq := sh.warehouseSyncSeq.Add(1)
	cleanBot := strings.TrimSpace(botID)
	var client *ipc.Client
	if sh.wb != nil && sh.wb.ade != nil {
		client = sh.wb.ade.DaemonClient()
	}
	dataDir := resolveDataDir(sh.cfg.DataDir)
	go func() {
		if sh.closed.Load() || sh.livestreamSuspended.Load() || sh.surfaceDeactGen.Load() != deactGen {
			return
		}
		var list []bothome.WarehouseSummary
		var err error
		if client != nil && !client.Closed() {
			ctx, cancel := sh.surfaceRPCCtx(8 * time.Second)
			list, err = NewBotUIRPCClient(client).ListWarehouse(ctx, cleanBot, "", "")
			cancel()
		} else {
			list, err = bothome.ListWarehouse(dataDir, botHome, "", "")
		}
		if err != nil {
			return
		}
		sh.postWarehouseSnapshotUI(list, seq, deactGen)
	}()
}

func (sh *Shell) upsertBoardRecordUI(rec bothome.BoardRecord) {
	if sh == nil || sh.boardsSig == nil || strings.TrimSpace(rec.ID) == "" {
		return
	}
	cur := sh.boardsSig.Peek()
	next := make([]bothome.BoardRecord, len(cur))
	replaced := false
	for i := range cur {
		if cur[i].ID == rec.ID {
			next[i] = rec
			replaced = true
		} else {
			next[i] = cur[i]
		}
	}
	if !replaced {
		next = append(next, rec)
	}
	sh.boardsSyncSeq.Add(1)
	sh.boardsSig.Set(next)
}

func (sh *Shell) clearCanvasBoardLinkUI(boardID string) {
	cleanID := strings.TrimSpace(boardID)
	if sh == nil || cleanID == "" || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	sh.wb.ade.ForEachChatSession(func(sess *chatui.SessionState) {
		if sess == nil || !sess.EnableOpenUI {
			return
		}
		if sess.CanvasBoardID != nil && strings.TrimSpace(sess.CanvasBoardID.Peek()) == cleanID {
			sess.CanvasBoardID.Set("")
		}
		if sess.CanvasList != nil {
			cur := slices.Clone(sess.CanvasList.Peek())
			changed := false
			for i := range cur {
				if strings.TrimSpace(cur[i].BoardID) == cleanID {
					cur[i].BoardID = ""
					changed = true
				}
			}
			if changed {
				sess.SetCanvasList(cur)
			}
		}
	})
}

func (sh *Shell) pruneCanvasBoardLinksUI(liveBoards []bothome.BoardRecord) {
	if sh == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	live := make(map[string]struct{}, len(liveBoards))
	for _, b := range liveBoards {
		if id := strings.TrimSpace(b.ID); id != "" {
			live[id] = struct{}{}
		}
	}
	sh.wb.ade.ForEachChatSession(func(sess *chatui.SessionState) {
		if sess == nil || !sess.EnableOpenUI {
			return
		}
		if sess.CanvasBoardID != nil {
			if bid := strings.TrimSpace(sess.CanvasBoardID.Peek()); bid != "" {
				if _, ok := live[bid]; !ok {
					sess.CanvasBoardID.Set("")
				}
			}
		}
	})
}

func (sh *Shell) editBoardStateAsync(boardID, fieldKey string, value any, expectedRev int64) {
	cleanID := strings.TrimSpace(boardID)
	cleanField := strings.TrimSpace(fieldKey)
	if cleanID == "" || cleanField == "" || !sh.hasSurfaceDaemon() {
		return
	}
	deactGen := sh.surfaceDeactGen.Load()
	go func() {
		ctx, cancel := sh.surfaceRPCCtx(10 * time.Second)
		defer cancel()
		updated, err := sh.wb.ade.EditBoard(ctx, cleanID, cleanField, value, expectedRev)
		if sh.surfaceDeactGen.Load() != deactGen {
			return
		}
		if err != nil {
			sh.refreshBoardsForGenAsync(deactGen)
			return
		}
		sh.postSurfaceUIForGen(deactGen, func() {
			sh.upsertBoardRecordUI(updated)
		})
	}()
}

func (sh *Shell) unpinBoardAsync(boardID string) {
	cleanID := strings.TrimSpace(boardID)
	if cleanID == "" || !sh.hasSurfaceDaemon() {
		return
	}
	deactGen := sh.surfaceDeactGen.Load()
	go func() {
		ctx, cancel := sh.surfaceRPCCtx(10 * time.Second)
		defer cancel()
		if _, err := sh.wb.ade.UnpinBoard(ctx, cleanID); err != nil {
			if sh.surfaceDeactGen.Load() == deactGen {
				sh.refreshBoardsForGenAsync(deactGen)
			}
			return
		}
		sh.postSurfaceUIForGen(deactGen, func() {
			if sh.boardsSig != nil {
				cur := sh.boardsSig.Peek()
				next := make([]bothome.BoardRecord, 0, len(cur))
				for _, b := range cur {
					if b.ID != cleanID {
						next = append(next, b)
					}
				}
				sh.boardsSyncSeq.Add(1)
				sh.boardsSig.Set(next)
			}
			sh.pruneFeedLeaseEntriesForBoard(cleanID)
			sh.clearCanvasBoardLinkUI(cleanID)
		})
	}()
}

func (sh *Shell) resolveBotActionSession(
	botID, fallbackChatID, fallbackTitle string,
	openIfMissing bool,
) *chatui.SessionState {
	cleanBotID := strings.TrimSpace(botID)
	var sess *chatui.SessionState
	if sh.wb != nil && sh.wb.ade != nil && cleanBotID != "" {
		if activeTabID := strings.TrimSpace(sh.ActiveChatTabID()); activeTabID != "" {
			if activeSess := sh.ChatSessionForTab(activeTabID); activeSess != nil &&
				activeSess.EnableOpenUI && sh.sessionMatchesBotID(activeSess.SessionID, cleanBotID) {
				sess = activeSess
			}
		}
		if sess == nil {
			sh.wb.ade.ForEachChatSession(func(candidate *chatui.SessionState) {
				if sess != nil || candidate == nil || !candidate.EnableOpenUI {
					return
				}
				if sh.sessionMatchesBotID(candidate.SessionID, cleanBotID) {
					sess = candidate
				}
			})
		}
		if sess == nil && openIfMissing && sh.BotsEnabled() {
			if tabID := sh.OpenBotChatTab(cleanBotID, fallbackChatID, "", true); tabID != "" {
				sess = sh.ChatSessionForTab(tabID)
			}
		}
	}
	if sess == nil {
		sessID := "bot-" + cleanBotID + "-" + fallbackChatID
		if cleanBotID == "" {
			sessID = "bot-surface-" + fallbackChatID
		}
		sess = chatui.NewSessionState(sessID, fallbackTitle)
		sess.EnableOpenUI = true
		sess.IsBotSession = true
	}
	return sess
}

func (sh *Shell) handleBoardOpenUIAction(board bothome.BoardRecord, ev openui.ActionEvent) {
	if sh == nil {
		return
	}
	botID := firstNonEmptyString(board.BotID, sh.firstActiveBotID())
	sess := sh.resolveBotActionSession(botID, "default", board.Title, ev.Type == "continue_conversation")
	sh.handleBotOpenUIAction(sess, ev)
}

func (sh *Shell) firstActiveBotID() string {
	if sh == nil {
		return ""
	}
	if activeTabID := strings.TrimSpace(sh.ActiveChatTabID()); activeTabID != "" {
		if activeSess := sh.ChatSessionForTab(activeTabID); activeSess != nil && activeSess.EnableOpenUI {
			if id := sh.resolveBotIDForSession(activeSess); id != "" {
				return id
			}
		}
	}
	if sh.wb != nil && sh.wb.ade != nil {
		mod := sh.wb.ade.BotsModule()
		if mod == nil && sh.BotsEnabled() {
			mod = sh.ensureBotsModule()
		}
		if mod != nil {
			if list := mod.State.Bots.Peek(); len(list) > 0 {
				return strings.TrimSpace(list[0].ID)
			}
		}
	}
	if sh.chatTabs != nil {
		for _, entry := range sh.chatTabs.Peek() {
			if isBotChatSessionID(entry.SessionID) {
				if sess := sh.ChatSessionForTab(entry.ID); sess != nil {
					if id := sh.resolveBotIDForSession(sess); id != "" {
						return id
					}
				}
			}
		}
	}
	if sh.wb != nil && sh.wb.ade != nil {
		found := ""
		sh.wb.ade.ForEachChatSession(func(candidate *chatui.SessionState) {
			if found != "" || candidate == nil || !candidate.EnableOpenUI {
				return
			}
			found = sh.resolveBotIDForSession(candidate)
		})
		if found != "" {
			return found
		}
	}
	sh.botMetaMu.RLock()
	if len(sh.botMeta) > 0 {
		ids := make([]string, 0, len(sh.botMeta))
		for id := range sh.botMeta {
			if clean := strings.TrimSpace(id); clean != "" {
				ids = append(ids, clean)
			}
		}
		sh.botMetaMu.RUnlock()
		if len(ids) > 0 {
			slices.Sort(ids)
			return ids[0]
		}
		return ""
	}
	sh.botMetaMu.RUnlock()
	return ""
}

func (sh *Shell) openWarehouseTemplate(templateID, botID, sessionID string, pinDirectly bool) {
	cleanTpl := strings.TrimSpace(templateID)
	if cleanTpl == "" || !sh.hasSurfaceDaemon() {
		return
	}
	cleanBot := strings.TrimSpace(botID)
	cleanSess := strings.TrimSpace(sessionID)
	if pinDirectly {
		deactGen := sh.surfaceDeactGen.Load()
		go func() {
			ctx, cancel := sh.surfaceRPCCtx(10 * time.Second)
			defer cancel()
			pinned, err := sh.wb.ade.PinBoard(ctx, BoardPinRequest{
				BotID:         cleanBot,
				SessionID:     cleanSess,
				FromWarehouse: cleanTpl,
			})
			if err != nil || sh.surfaceDeactGen.Load() != deactGen {
				return
			}
			sh.postSurfaceUIForGen(deactGen, func() {
				sh.upsertBoardRecordUI(pinned)
				sh.SetRightBoardOpen(true)
			})
		}()
		return
	}

	var sess *chatui.SessionState
	if cleanSess != "" {
		sess = sh.wb.ade.ChatSession(cleanSess)
		if sess != nil && sess.EnableOpenUI {
			sh.ActivateChatTab(chatTabPrefix + cleanSess)
			if cleanBot == "" {
				cleanBot = sh.resolveBotIDForSession(sess)
			}
		} else {
			sess = nil
		}
	}
	if sess == nil {
		if !sh.BotsEnabled() {
			return
		}
		if cleanBot == "" {
			cleanBot = sh.firstActiveBotID()
		}
		if cleanBot == "" {
			return
		}
		chatID := firstNonEmptyString(sh.lastOpenChatForBot(cleanBot), sh.firstKnownChatForBot(cleanBot), "default")
		if tabID := sh.OpenBotChatTab(cleanBot, chatID, "", true); tabID != "" {
			sess = sh.ChatSessionForTab(tabID)
		}
	}
	if sess == nil || !sess.EnableOpenUI {
		return
	}
	activeSeq := sh.nextCanvasActiveSeq(sess.SessionID)
	go func() {
		ctx, cancel := sh.surfaceRPCCtx(10 * time.Second)
		defer cancel()
		openTrue := true
		rec, err := sh.wb.ade.CreateCanvas(ctx, CanvasCreateRequest{
			BotID:         cleanBot,
			SessionID:     sess.SessionID,
			FromWarehouse: cleanTpl,
			Open:          &openTrue,
		})
		if err != nil {
			sh.setChatNotice(sess, err.Error())
			return
		}
		sh.postChatUI(sess, func() {
			if sh.canvasActiveSeq(sess.SessionID) == activeSeq {
				sess.SyncCanvas(rec, true)
			}
			sh.upsertCanvasSummary(sess, rec)
		})
		sh.fetchBotCanvasesAsync(sess, firstNonEmptyString(rec.BotID, cleanBot))
	}()
}

func (sh *Shell) saveWarehouseTemplateAsync(
	botID, sessionID, id, name, desc string,
	tags []string,
	openuiSource string,
) {
	if strings.TrimSpace(openuiSource) == "" || !sh.hasSurfaceDaemon() {
		return
	}
	cleanBot := strings.TrimSpace(botID)
	botHome := ""
	if cleanBot != "" {
		botHome = sh.botFolderForID(cleanBot)
	}
	deactGen := sh.surfaceDeactGen.Load()
	go func() {
		ctx, cancel := sh.surfaceRPCCtx(10 * time.Second)
		defer cancel()
		_, err := sh.wb.ade.SaveWarehouseTemplate(ctx, WarehouseSaveRequest{
			ID:           strings.TrimSpace(id),
			Name:         strings.TrimSpace(name),
			Description:  strings.TrimSpace(desc),
			Tags:         slices.Clone(tags),
			OpenUISource: openuiSource,
			BotID:        cleanBot,
			SessionID:    strings.TrimSpace(sessionID),
		})
		if err != nil {
			return
		}
		sh.refreshWarehouseForGenAsync(cleanBot, botHome, deactGen)
	}()
}

func (sh *Shell) deleteWarehouseTemplateAsync(templateID string) {
	cleanID := strings.TrimSpace(templateID)
	if cleanID == "" || !sh.hasSurfaceDaemon() {
		return
	}
	deactGen := sh.surfaceDeactGen.Load()
	go func() {
		ctx, cancel := sh.surfaceRPCCtx(10 * time.Second)
		defer cancel()
		if _, err := sh.wb.ade.DeleteWarehouseTemplate(ctx, cleanID); err != nil {
			return
		}
		sh.refreshWarehouseForGenAsync("", "", deactGen)
	}()
}
