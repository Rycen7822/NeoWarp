package desktop

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/files"
	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/preview"
	"github.com/Rycen7822/NeoWarp/internal/desktop/projects"
	"github.com/Rycen7822/NeoWarp/internal/desktop/research"
	"github.com/Rycen7822/NeoWarp/internal/desktop/review"
	"github.com/Rycen7822/NeoWarp/internal/desktop/toolbelt"
	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	"github.com/Rycen7822/NeoWarp/internal/runner/journal"
	ptyrunner "github.com/Rycen7822/NeoWarp/internal/runner/pty"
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
	LeftFiles    LeftPane = "files"
	LeftProjects LeftPane = "projects"
)

// Additional P1b right-hand workbench inspector panes alongside PaneEditor/PaneDiff,
// plus on-demand ADE panes (Declarative, Approvals, Research).
const (
	PanePreview     InspectorPane = "preview"
	PaneReview      InspectorPane = "review"
	PaneDeclarative InspectorPane = "declarative"
	PaneApprovals   InspectorPane = "approvals"
	PaneResearch    InspectorPane = "research"
)

// workbench owns the P1b 3-pane desktop workbench services and panel states.
// All heavy background supervisors (LSP, WSL runner, persistent PTY runner)
// remain strictly lazy in base terminal mode: zero child processes are spawned
// at startup until explicitly acquired on demand.
type workbench struct {
	host       workspace.Host
	mapper     workspace.PathMapper
	gitService workspace.GitService
	lspMgr     *wslsp.Manager
	sessStore  *wssessions.Store
	wslSup     *wslrunner.Supervisor

	ptyMgr *ptyrunner.Manager
	ade    *ADEHost

	leftSidebar *kit.SidebarState
	leftPane    *ui.Signal[LeftPane]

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

	var sessStore *wssessions.Store
	var catalog domain.Catalog
	showHistory := false
	if dir := strings.TrimSpace(sh.cfg.DataDir); dir != "" {
		sessStore = wssessions.NewStore(dir)
		if loaded, loadErr := sessStore.Load(); loadErr == nil {
			catalog = loaded.Catalog
			showHistory = loaded.ShowHistory
		}
	}

	sh.mu.RLock()
	tokens := sh.tokens
	layout := sh.settings.Layout
	sh.mu.RUnlock()

	leftOpen := layout.SidebarOpen
	if sh.cfg.LeftSidebarOpen != nil {
		leftOpen = *sh.cfg.LeftSidebarOpen
	}
	leftWidth := float32(layout.SidebarWidth)
	if leftWidth <= 0 {
		leftWidth = float32(tokens.Ruler.SidebarDefaultWidth)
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
		host:           host,
		mapper:         mapper,
		gitService:     gitSvc,
		lspMgr:         lspMgr,
		sessStore:      sessStore,
		wslSup:         wslSup,
		leftSidebar:    kit.NewSidebarState(tokens.Ruler, leftOpen, leftWidth),
		leftPane:       ui.NewSignal(LeftFiles),
		projectsState:  projects.NewState(catalog, showHistory),
		toolbeltState:  toolbelt.NewState(),
		onExternalOpen: sh.cfg.ExternalOpener,
		onCopyText:     sh.cfg.ClipboardCopy,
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
	adeHost, adeErr := NewADEHost(ADEHostConfig{
		DataDir:                sh.cfg.DataDir,
		WorkspaceRoot:          repoRoot,
		Tokens:                 tokens,
		ExtensionHostOptions:   sh.cfg.ExtensionHostOptions,
		PluginDiscoveryRoots:   sh.cfg.PluginDiscoveryRoots,
		DeclarativeCallbacks:   sh.cfg.DeclarativeCallbacks,
		PolicyEngine:           sh.cfg.PolicyEngine,
		ResearchArtifactLimits: sh.cfg.ResearchArtifactLimits,
		PDFLimits:              sh.cfg.PDFLimits,
		PDFNativeViewer:        sh.cfg.PDFNativeViewer,
		PDFSystemLauncher:      sh.cfg.PDFSystemLauncher,
		DaemonDialer:           sh.cfg.DaemonDialer,
		DaemonClientConfig:     sh.cfg.DaemonClientConfig,
		OnCopy:                 wb.onCopyText,
	})
	if adeErr != nil {
		return adeErr
	}
	wb.ade = adeHost
	if repoRoot != "" {
		_ = wb.filesModel.SetRoot(ctx, repoRoot)
	}
	sh.wb = wb
	// Populate Git diff counts asynchronously on live interactive launches only
	// (skip in mock ConnFactory/Terminal unit tests so test setup stays deterministic).
	if repoRoot != "" && sh.cfg.ConnFactory == nil && sh.cfg.TerminalConn == nil && sh.cfg.Terminal == nil {
		go func() {
			_ = sh.RefreshGitReview(context.Background())
		}()
	}
	return nil
}

func (sh *Shell) closeWorkbench() {
	if sh.wb == nil {
		return
	}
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
	if sh.wb.ptyMgr != nil {
		_ = sh.wb.ptyMgr.Close()
	}
	if sh.wb.ade != nil {
		_ = sh.wb.ade.Close(context.Background())
	}
}

// PathMapper returns the workspace host path mapper (Windows/UNC/Linux/Clipboard).
func (sh *Shell) PathMapper() workspace.PathMapper { return sh.wb.mapper }

// GitService returns the workspace GitService (local or WSL-delegated).
func (sh *Shell) GitService() workspace.GitService { return sh.wb.gitService }

// LSPManager returns the lazy refcounted LSP supervisor (zero startup servers).
func (sh *Shell) LSPManager() *wslsp.Manager { return sh.wb.lspMgr }

// WSLSupervisor returns the lazy per-distro WSL runner supervisor.
func (sh *Shell) WSLSupervisor() *wslrunner.Supervisor { return sh.wb.wslSup }

// PersistentPTYManager lazily initializes and returns the persistent PTY runner
// manager on first demand (nil until called, keeping base mode zero-daemon).
func (sh *Shell) PersistentPTYManager() (*ptyrunner.Manager, error) {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if sh.wb.ptyMgr != nil {
		return sh.wb.ptyMgr, nil
	}
	opts := ptyrunner.ManagerOptions{}
	if dir := strings.TrimSpace(sh.cfg.DataDir); dir != "" {
		j, err := journal.Open(filepath.Join(dir, "runner-journal.jsonl"))
		if err != nil {
			return nil, fmt.Errorf("desktop: open runner journal: %w", err)
		}
		opts.Journal = j
	}
	sh.wb.ptyMgr = ptyrunner.NewManager(opts)
	return sh.wb.ptyMgr, nil
}

// HasPersistentPTYManager reports whether the persistent PTY manager was initialized.
func (sh *Shell) HasPersistentPTYManager() bool {
	sh.mu.RLock()
	defer sh.mu.RUnlock()
	return sh.wb != nil && sh.wb.ptyMgr != nil
}

// LeftSidebarState returns the shared left ResizableSidebar state (Files + Projects).
func (sh *Shell) LeftSidebarState() *kit.SidebarState { return sh.wb.leftSidebar }

// LeftPane returns the currently active left sidebar view (LeftFiles or LeftProjects).
func (sh *Shell) LeftPane() LeftPane { return sh.wb.leftPane.Peek() }

// OpenLeftPane expands the shared left sidebar and selects pane without altering width.
func (sh *Shell) OpenLeftPane(pane LeftPane) {
	sh.wb.leftPane.Set(pane)
	sh.wb.leftSidebar.SetOpen(true)
}

// ToggleLeftPane switches to pane (opening if closed) or collapses when already showing pane.
func (sh *Shell) ToggleLeftPane(pane LeftPane) {
	if sh.wb.leftSidebar.IsOpen() && sh.wb.leftPane.Peek() == pane {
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
	sh.wb.leftSidebar.SetOpen(!sh.wb.leftSidebar.IsOpen())
}

// ToggleGitReview opens the right Git Review drawer (refreshing live diffs) or
// closes it back to full-width terminal when already open.
func (sh *Shell) ToggleGitReview() {
	if sh.wb == nil {
		return
	}
	if sh.mode.Peek() == ModeSplit && sh.inspector.Peek() == PaneReview {
		sh.SetMode(ModeTerminal)
		return
	}
	sh.inspector.Set(PaneReview)
	if sh.mode.Peek() != ModeSplit {
		sh.mode.Set(ModeSplit)
	}
	_ = sh.RefreshGitReview(context.Background())
}

// FilesModel returns the virtualized Files tree model.
func (sh *Shell) FilesModel() *files.TreeModel { return sh.wb.filesModel }

// ProjectsState returns the virtualized Projects sidebar state.
func (sh *Shell) ProjectsState() *projects.State { return sh.wb.projectsState }

// ToolbeltState returns the bottom on-demand CLI Agent Toolbelt & Rich Input state.
func (sh *Shell) ToolbeltState() *toolbelt.State { return sh.wb.toolbeltState }

// PreviewState returns the right-hand bounded text/image preview panel state.
func (sh *Shell) PreviewState() *preview.PanelState { return sh.wb.previewState }

// ReviewState returns the right-hand Dual-View Git Review panel state.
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
	err := sh.wb.ade.DeactivateAllOptional(ctx)
	switch sh.inspector.Peek() {
	case PaneDeclarative, PaneApprovals, PaneResearch:
		sh.inspector.Set(PaneEditor)
	}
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
	sh.inspector.Set(PaneResearch)
	if sh.mode.Peek() != ModeSplit {
		sh.mode.Set(ModeSplit)
	}
	return rwb
}

// OpenDeclarativePane activates the right-hand Declarative Views pane.
func (sh *Shell) OpenDeclarativePane() *DeclarativeHost {
	if sh.wb == nil || sh.wb.ade == nil {
		return nil
	}
	dh := sh.wb.ade.DeclarativeHost()
	sh.inspector.Set(PaneDeclarative)
	if sh.mode.Peek() != ModeSplit {
		sh.mode.Set(ModeSplit)
	}
	return dh
}

// OpenApprovalsPane activates the right-hand L2/L3 Approvals Panel pane.
func (sh *Shell) OpenApprovalsPane() {
	if sh.wb == nil || sh.wb.ade == nil {
		return
	}
	_ = sh.wb.ade.SyncApprovals()
	sh.inspector.Set(PaneApprovals)
	if sh.mode.Peek() != ModeSplit {
		sh.mode.Set(ModeSplit)
	}
}

// SetWorkspaceRoot updates the workspace root for Files tree, Git Review, and
// LSP capability annotation (annotation-only; never auto-starts LSP servers).
func (sh *Shell) SetWorkspaceRoot(ctx context.Context, rootDir string) error {
	clean := strings.TrimSpace(rootDir)
	if clean == "" {
		return nil
	}
	sh.wb.lspMgr.AnnotateWorkspace(workspace.WorkspaceID("local-default"), clean)
	sh.mu.RLock()
	tokens := sh.tokens
	sh.mu.RUnlock()
	sh.wb.reviewState = review.NewPanelState(clean, tokens, wsgit.DefaultSizeLimits())
	if sh.wb.ade != nil {
		sh.wb.ade.SetWorkspaceRoot(clean)
	}
	if err := sh.wb.filesModel.SetRoot(ctx, clean); err != nil {
		return err
	}
	sh.bumpChrome()
	return nil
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
	sh.inspector.Set(PanePreview)
	if sh.mode.Peek() != ModeSplit {
		sh.mode.Set(ModeSplit)
	}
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
		sh.inspector.Set(PanePreview)
		if sh.mode.Peek() != ModeSplit {
			sh.mode.Set(ModeSplit)
		}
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
// synchronizes the compact Git status badge on the titlebar and bottom bar.
func (sh *Shell) RefreshGitReview(ctx context.Context) error {
	if err := sh.wb.reviewState.LoadWorktree(ctx, sh.wb.gitService); err != nil {
		return err
	}
	sh.wb.toolbeltState.SetGitStatus(sh.wb.reviewState.RepoStatus())
	if sh.gitDiffRev != nil {
		sh.gitDiffRev.Set(sh.gitDiffRev.Peek() + 1)
	}
	return nil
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
	if sh.wb.sessStore == nil {
		sh.wb.sessStore = wssessions.NewStore(dataDir)
	}
	if loaded, loadErr := sh.wb.sessStore.Load(); loadErr == nil {
		sh.wb.projectsState.SetCatalog(loaded.Catalog)
		sh.wb.projectsState.SetShowHistory(loaded.ShowHistory)
	}
	return res, nil
}

func (sh *Shell) renderLeftSidebar(tokens kit.Tokens) {
	iconSz := float32(tokens.Ruler.IconGlyphSize) - 2
	kit.ResizableSidebar(kit.ResizableSidebarProps{
		Tokens:      tokens,
		State:       sh.wb.leftSidebar,
		Side:        kit.SidebarLeft,
		Label:       "Workbench sidebar",
		HandleLabel: "Resize workbench sidebar",
		Content: func() {
			ui.Column().Style(
				s.Width(s.Fill),
				s.Height(s.Fill),
				s.MinWidth(0),
				s.MinHeight(0),
				s.Background(kit.Color(tokens.Palette.Raw.Background)),
			).Children(func() {
				// Single Rust 0.2.0 38px left sidebar header: FileCopy + Folder switcher + title + close.
				ui.Row().Style(
					s.Width(s.Fill),
					s.Height(38),
					s.NoShrink(true),
					s.Align(s.Center),
					s.Gap(4),
					s.Padding(0, 8),
					s.Background(kit.Color(tokens.Palette.Raw.Background)),
					s.BorderWidth(0, 0, float32(tokens.Ruler.PanelSeparatorWidth), 0),
					s.BorderColor(kit.Color(tokens.Palette.Outline)),
				).Children(func() {
					sh.leftPaneIconTab(tokens, "Sidebar "+sh.tr.T(i18n.KeyFilesTitle), icons.FileCopy, LeftFiles)
					sh.leftPaneIconTab(tokens, "Sidebar "+sh.tr.T(i18n.KeyProjectsTitle), icons.Folder, LeftProjects)
					ui.Text(func() string {
						if sh.wb.leftPane.Get() == LeftProjects {
							return sh.tr.T(i18n.KeyProjectsTitle)
						}
						return sh.tr.T(i18n.KeyFilesTitle)
					}).Style(
						kit.ApplyUIFont(tokens.UIFont),
						s.FontSize(tokens.UIFont.Size+1),
						s.TextColor(kit.Color(tokens.Palette.TextSub)),
						s.Margin(0, 0, 0, 6),
						s.NoWrap(true),
					)
					ui.Spacer()
					sh.renderTitleIconAction(tokens, "Close sidebar", nil, func() {
						sh.wb.leftSidebar.SetOpen(false)
					}, func() {
						icons.Render(icons.Close, iconSz-2)
					})
				})

				ui.Box().Style(
					s.Grow(1),
					s.Width(s.Fill),
					s.MinHeight(0),
				).Children(func() {
					ui.Dynamic(func() {
						pane := sh.wb.leftPane.Get()
						ui.Untrack(func() struct{} {
							if pane == LeftProjects {
								sh.renderProjectsPanel(tokens)
							} else {
								sh.renderFilesPanel(tokens)
							}
							return struct{}{}
						})
					})
				})
			})
		},
	})
}

func (sh *Shell) leftPaneIconTab(tokens kit.Tokens, label, iconName string, target LeftPane) {
	iconSz := float32(tokens.Ruler.IconGlyphSize)
	sh.renderTitleIconAction(tokens, label, func() bool {
		return sh.wb.leftPane.Get() == target
	}, func() {
		sh.wb.leftPane.Set(target)
	}, func() {
		icons.Render(iconName, iconSz)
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
			_ = sh.OpenPreviewPath(context.Background(), row.FullPath, sh.wb.reviewState.RepoRoot())
		},
		OnCopyPath: func(formatted string) {
			if sh.wb.onCopyText != nil {
				_ = sh.wb.onCopyText(formatted)
			}
		},
	})
}

func (sh *Shell) renderProjectsPanel(tokens kit.Tokens) {
	projects.Panel(projects.Props{
		Tokens:     tokens,
		State:      sh.wb.projectsState,
		Title:      sh.tr.T(i18n.KeyProjectsTitle),
		HideHeader: true,
		OnResume: func(req projects.ResumeRequest) {
			if req.Err != nil {
				return
			}
			if term := sh.Terminal(); term != nil && strings.TrimSpace(req.Command) != "" {
				term.Send([]byte(req.Command + "\r"))
			}
		},
		OnToggleProjectPin: func(projectID string, _ bool) {
			if sh.wb.sessStore != nil {
				_, _ = sh.wb.sessStore.ToggleProjectPin(projectID)
			}
		},
		OnToggleSessionPin: func(projectID, sessionID string, _ bool) {
			if sh.wb.sessStore != nil {
				_, _ = sh.wb.sessStore.ToggleSessionPin(projectID, sessionID)
			}
		},
		OnToggleHistory: func(show bool) {
			if sh.wb.sessStore != nil {
				_, _ = sh.wb.sessStore.SetShowHistory(show)
			}
		},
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
			sh.inspector.Set(PaneReview)
			if sh.mode.Peek() != ModeSplit {
				sh.mode.Set(ModeSplit)
			}
		},
		OnFocusTerminal: func() {
			if sh.focusTerm != nil {
				sh.focusTerm()
			}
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
	sh.wb.ade.RenderApprovalsPanel(tokens, "operator")
}

func (sh *Shell) renderResearchPane() {
	if sh.wb == nil || sh.wb.ade == nil {
		return
	}
	rwb := sh.wb.ade.OpenResearchWorkbench()
	research.Panel(research.PanelProps{
		State: rwb,
		Label: "Vibe Research Workbench",
	})
}

func (sh *Shell) renderBottomContextBar(tokens kit.Tokens) {
	p := tokens.Palette
	r := tokens.Ruler
	sep := float32(r.PanelSeparatorWidth)
	chipFontSize := max(tokens.TerminalFont.Size-2, 13)
	iconSz := chipFontSize

	ui.Show(func() bool { return !sh.wb.toolbeltState.Agent.Get().Active }, func() {
		ui.Row().Role(ui.RoleRegion).Label("Terminal context bar").Style(
			s.Width(s.Fill),
			s.NoShrink(true),
			s.Align(s.Center),
			s.Gap(8),
			s.Padding(12, 14),
			s.Background(kit.Color(p.Raw.Background)),
			s.BorderWidth(sep, 0, 0, 0),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			ui.Dynamic(func() {
				cwd := sh.activeCWD.Get()
				_ = sh.gitDiffRev.Get()
				branch, changedFiles, added, deleted := sh.gitDiffSummary()
				ui.Untrack(func() struct{} {
					if cwd != "" {
						cwdColor := p.Raw.ANSI.Normal.Cyan
						sh.renderContextChip(tokens, "Open workspace files", func() {
							sh.OpenLeftPane(LeftFiles)
						}, func() {
							ui.Box().Style(s.TextColor(kit.Color(cwdColor)), s.NoShrink(true)).Children(func() {
								icons.Render(icons.Folder, iconSz)
							})
							ui.Text(elideStartPath(cwd, 42)).Style(
								kit.ApplyTerminalFont(tokens.TerminalFont),
								s.FontSize(chipFontSize),
								s.FontWeight(s.Semibold),
								s.TextColor(kit.Color(cwdColor)),
								s.NoWrap(true),
							)
						})
					}
					if branch != "" {
						sh.renderContextChip(tokens, "Git branch", func() {
							sh.ToggleGitReview()
						}, func() {
							ui.Box().Style(s.TextColor(kit.Color(p.StatusGreen)), s.NoShrink(true)).Children(func() {
								icons.Render(icons.Git, iconSz)
							})
							ui.Text(branch).Style(
								kit.ApplyTerminalFont(tokens.TerminalFont),
								s.FontSize(chipFontSize),
								s.FontWeight(s.Semibold),
								s.TextColor(kit.Color(p.StatusGreen)),
								s.NoWrap(true),
							)
						})
					}
					if changedFiles > 0 || added > 0 || deleted > 0 {
						sh.renderContextChip(tokens, "Open Git Review", func() {
							sh.ToggleGitReview()
						}, func() {
							ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
								icons.Render(icons.File, iconSz)
							})
							kit.TabularText(
								fmt.Sprintf("%d", changedFiles),
								kit.ApplyTerminalFont(tokens.TerminalFont),
								s.FontSize(chipFontSize),
								s.FontWeight(s.Semibold),
								s.TextColor(kit.Color(p.TextSub)),
							)
							ui.Text("\u2022").Style(
								kit.ApplyUIFont(tokens.UIFont),
								s.TextColor(kit.Color(p.TextHint)),
								s.NoWrap(true),
							)
							kit.TabularText(
								kit.FormatDiffAddition(added),
								kit.ApplyTerminalFont(tokens.TerminalFont),
								s.FontSize(chipFontSize),
								s.FontWeight(s.Semibold),
								s.TextColor(kit.Color(p.Raw.ANSI.Bright.Green)),
							)
							kit.TabularText(
								kit.FormatDiffDeletion(deleted),
								kit.ApplyTerminalFont(tokens.TerminalFont),
								s.FontSize(chipFontSize),
								s.FontWeight(s.Semibold),
								s.TextColor(kit.Color(p.Raw.ANSI.Bright.Red)),
							)
						})
					}
					return struct{}{}
				})
			})
		})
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

func (sh *Shell) renderContextChip(tokens kit.Tokens, label string, onClick func(), content func()) {
	p := tokens.Palette
	r := tokens.Ruler
	ui.ButtonBase().Label(label).OnClick(onClick).Style(
		s.Height(28),
		s.Padding(0, 8),
		s.Align(s.Center),
		s.Gap(6),
		s.Radius(float32(r.ControlRadius)),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(p.Outline)),
		s.Hover(s.Background(kit.Color(p.Surface2))),
		s.Cursor(s.CursorPointer),
		s.NoShrink(true),
	).Children(content)
}

func elideStartPath(path string, maxRunes int) string {
	runes := []rune(path)
	if len(runes) <= maxRunes || maxRunes <= 4 {
		return path
	}
	return "..." + string(runes[len(runes)-(maxRunes-3):])
}
