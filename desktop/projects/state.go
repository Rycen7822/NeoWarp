package projects

import (
	"cmp"
	"errors"
	"path"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	coreprojects "github.com/Rycen7822/NeoWarp/core/projects"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/egoist/mygo/ui"
)

const (
	GroupByProject = "project"
	GroupByStatus  = "status"

	SortByRecent = "recent"
	SortByName   = "name"
	SortByManual = "manual"

	AddModeBrowse = "browse"
	AddModeClone  = "clone"
	AddModeCreate = "create"

	LaunchSurfaceChat     = "chat"
	LaunchSurfaceTerminal = "terminal"
)

var ErrWSLWindowsDriveRefused = errors.New("projects: windows drive path refused for WSL environment")

type RowKind uint8

const (
	RowProject RowKind = iota + 1
	RowWorktree
	RowAgent
	RowStatusHeader
)

// Row is a comparable flattened list entry for ui.List and slices.Equal.
type Row struct {
	Kind           RowKind
	Key            string
	ProjectID      string
	WorkspaceID    string
	SessionID      string
	EnvKind        string
	EnvLabel       string
	ProjectKind    string
	IconKind       string
	IconValue      string
	BadgeColor     string
	Title          string
	Subtitle       string
	Path           string
	Agent          string
	Status         string
	RelativeAge    string
	IsMain         bool
	Pinned         bool
	Unread         bool
	Hidden         bool
	ShowEnvBadge   bool
	IsFirst        bool
	HasCustomTitle bool
	WorkspaceCount int
}

type CreateAndLaunchRequest struct {
	Create         rpcv1.WorkspaceCreateParams
	Harness        string
	Surface        string
	ModelID        string
	Effort         string
	PermissionMode string
}

type Actions struct {
	RefreshCatalog   func(includeHidden bool)
	ListEnvironments func(cb func(rpcv1.EnvListResult, error))
	BrowseDir        func(envID, dirPath string, cb func(rpcv1.EnvBrowseDirResult, error))
	PickFolder       func(envID string, cb func(pickedPath string, err error))
	UpsertSSHHost    func(params rpcv1.EnvSSHUpsertParams, cb func(rpcv1.Environment, error))
	DeleteSSHHost    func(envID string, cb func(error))
	ImportSSHConfig  func(params rpcv1.EnvSSHImportConfigParams, cb func(rpcv1.EnvSSHImportConfigResult, error))

	InspectProject func(envID, dirPath string, cb func(rpcv1.ProjectInspectResult, error))
	AddProject     func(params rpcv1.ProjectAddParams, cb func(rpcv1.ProjectAddResult, error))
	UpdateProject  func(params rpcv1.ProjectUpdateParams, cb func(rpcv1.Project, error))
	RemoveProject  func(projectID string, cb func(error))

	ListBranches             func(projectID, envID string, cb func(rpcv1.WorkspaceBranchesResult, error))
	CreateAndLaunchWorkspace func(req CreateAndLaunchRequest, cb func(rpcv1.Workspace, error))
	UpdateWorkspace          func(params rpcv1.WorkspaceUpdateParams, cb func(rpcv1.Workspace, error))
	RemoveWorkspace          func(params rpcv1.WorkspaceRemoveParams, cb func(error))

	ProbeModels func(envID, agent string, cb func(models []chatui.ModelChoice, defaultModel string, err error))

	SelectProject        func(projectID string)
	ActivateWorkspace    func(projectID, workspaceID string)
	ActivateChatSession  func(projectID, workspaceID, sessionID string)
	OpenNewChat          func(projectID, workspaceID string)
	ListHarnessSessions  func(projectID, workspaceID string, cb func([]rpcv1.HarnessSessionSummary, error))
	ResumeHarnessSession func(projectID, workspaceID string, item rpcv1.HarnessSessionSummary, cb func(error))
	OpenNewTerminal      func(projectID, workspaceID string)
	OpenInFiles          func(projectID, workspaceID string)
	OpenInGitReview      func(projectID, workspaceID string)
	RenameChatSession    func(projectID, workspaceID, sessionID, title string, cb func(error))
	CloseChatSession     func(projectID, workspaceID, sessionID string)
	ContinueInTerminal   func(projectID, workspaceID, sessionID string)
}

type Props struct {
	Tokens       kit.Tokens
	State        *State
	Actions      Actions
	Title        string
	Collapsible  bool
	WindowPaused *ui.Signal[bool]
}

type State struct {
	Catalog             *ui.Signal[rpcv1.CatalogSnapshot]
	OpenChats           *ui.Signal[[]rpcv1.ChatSessionSummary]
	SSHCandidates       *ui.Signal[[]rpcv1.SSHConfigCandidate]
	DefaultAgent        *ui.Signal[string]
	ActiveProjectID     *ui.Signal[string]
	ActiveWorkspaceID   *ui.Signal[string]
	ActiveChatSessionID *ui.Signal[string]
	ActivityOpen        *ui.Signal[bool]
	SectionCollapsed    *ui.Signal[bool]
	ShowHidden          *ui.Signal[bool]
	GroupMode           *ui.Signal[string]
	SortMode            *ui.Signal[string]
	CollapsedProjects   *ui.Set[string]
	OnCollapseChange    func()
	Error               *ui.Signal[string]
	Notice              *ui.Signal[string]

	AddProjectOpen           *ui.Signal[bool]
	AddProjectEnvID          *ui.Signal[string]
	AddProjectMode           *ui.Signal[string]
	AddProjectBindID         *ui.Signal[string]
	NewWorkspaceOpen         *ui.Signal[bool]
	NewWorkspaceProjectID    *ui.Signal[string]
	NewWorkspaceEnvID        *ui.Signal[string]
	SSHHostDialogOpen        *ui.Signal[bool]
	RenameChatOpen           *ui.Signal[bool]
	RenameChatProjectID      *ui.Signal[string]
	RenameChatWorkspaceID    *ui.Signal[string]
	RenameChatSessionID      *ui.Signal[string]
	RenameChatInitialTitle   *ui.Signal[string]
	RenameChatError          *ui.Signal[string]
	ResumeHarnessOpen        *ui.Signal[bool]
	ResumeHarnessProjectID   *ui.Signal[string]
	ResumeHarnessWorkspaceID *ui.Signal[string]
	returnDialog             *ui.Signal[string]

	pointerNavMu     sync.Mutex
	pointerNavTarget string

	Now func() time.Time
}

func NewState() *State {
	return &State{
		Catalog:                  ui.NewSignalFunc(rpcv1.CatalogSnapshot{}, nil),
		OpenChats:                ui.NewSignalFunc([]rpcv1.ChatSessionSummary(nil), slices.Equal),
		SSHCandidates:            ui.NewSignalFunc([]rpcv1.SSHConfigCandidate(nil), nil),
		DefaultAgent:             ui.NewSignal(""),
		ActiveProjectID:          ui.NewSignal(""),
		ActiveWorkspaceID:        ui.NewSignal(""),
		ActiveChatSessionID:      ui.NewSignal(""),
		ActivityOpen:             ui.NewSignal(false),
		SectionCollapsed:         ui.NewSignal(false),
		ShowHidden:               ui.NewSignal(false),
		GroupMode:                ui.NewSignal(GroupByProject),
		SortMode:                 ui.NewSignal(SortByRecent),
		CollapsedProjects:        ui.NewSet[string](),
		Error:                    ui.NewSignal(""),
		Notice:                   ui.NewSignal(""),
		AddProjectOpen:           ui.NewSignal(false),
		AddProjectEnvID:          ui.NewSignal(coreprojects.EnvLocalID),
		AddProjectMode:           ui.NewSignal(AddModeBrowse),
		AddProjectBindID:         ui.NewSignal(""),
		NewWorkspaceOpen:         ui.NewSignal(false),
		NewWorkspaceProjectID:    ui.NewSignal(""),
		NewWorkspaceEnvID:        ui.NewSignal(""),
		SSHHostDialogOpen:        ui.NewSignal(false),
		RenameChatOpen:           ui.NewSignal(false),
		RenameChatProjectID:      ui.NewSignal(""),
		RenameChatWorkspaceID:    ui.NewSignal(""),
		RenameChatSessionID:      ui.NewSignal(""),
		RenameChatInitialTitle:   ui.NewSignal(""),
		RenameChatError:          ui.NewSignal(""),
		ResumeHarnessOpen:        ui.NewSignal(false),
		ResumeHarnessProjectID:   ui.NewSignal(""),
		ResumeHarnessWorkspaceID: ui.NewSignal(""),
		returnDialog:             ui.NewSignal(""),
	}
}

func (st *State) now() time.Time {
	if st != nil && st.Now != nil {
		return st.Now().UTC()
	}
	return time.Now().UTC()
}

// SetCatalog replaces the catalog snapshot with a defensive copy.
func (st *State) SetCatalog(snap rpcv1.CatalogSnapshot) {
	if st == nil || st.Catalog == nil {
		return
	}
	cloned := cloneCatalogSnapshot(snap)
	st.Catalog.Set(cloned)
	st.pruneActiveSelection(cloned)
}

func (st *State) SetOpenChats(items []rpcv1.ChatSessionSummary) {
	if st == nil || st.OpenChats == nil {
		return
	}
	cp := make([]rpcv1.ChatSessionSummary, 0, len(items))
	for _, it := range items {
		if strings.TrimSpace(it.SessionID) == "" || strings.TrimSpace(it.WorkspaceID) == "" {
			continue
		}
		cp = append(cp, it)
	}
	st.OpenChats.Set(cp)
}

func (st *State) ClearActiveSelection() {
	if st == nil {
		return
	}
	st.setPointerNavTarget("")
	if st.ActiveProjectID != nil && st.ActiveProjectID.Peek() != "" {
		st.ActiveProjectID.Set("")
	}
	if st.ActiveWorkspaceID != nil && st.ActiveWorkspaceID.Peek() != "" {
		st.ActiveWorkspaceID.Set("")
	}
	if st.ActiveChatSessionID != nil && st.ActiveChatSessionID.Peek() != "" {
		st.ActiveChatSessionID.Set("")
	}
}

func (st *State) pruneActiveSelection(snap rpcv1.CatalogSnapshot) {
	activeProj := ""
	if st.ActiveProjectID != nil {
		activeProj = strings.TrimSpace(st.ActiveProjectID.Peek())
	}
	activeWS := ""
	if st.ActiveWorkspaceID != nil {
		activeWS = strings.TrimSpace(st.ActiveWorkspaceID.Peek())
	}
	activeChat := ""
	if st.ActiveChatSessionID != nil {
		activeChat = strings.TrimSpace(st.ActiveChatSessionID.Peek())
	}
	if activeProj == "" && activeWS == "" && activeChat == "" {
		return
	}
	projExists := make(map[string]struct{}, len(snap.Projects))
	for _, p := range snap.Projects {
		projExists[p.ID] = struct{}{}
	}
	wsByID := make(map[string]rpcv1.Workspace, len(snap.Workspaces))
	for _, ws := range snap.Workspaces {
		if ws.ArchivedAt != nil && strings.TrimSpace(*ws.ArchivedAt) != "" {
			continue
		}
		if _, ok := projExists[ws.ProjectID]; !ok {
			continue
		}
		wsByID[ws.ID] = ws
	}

	pruned := false
	if activeProj != "" {
		if _, ok := projExists[activeProj]; !ok {
			st.ActiveProjectID.Set("")
			pruned = true
		}
	}
	wsValid := false
	if activeWS != "" {
		if _, ok := wsByID[activeWS]; ok {
			wsValid = true
		} else {
			st.ActiveWorkspaceID.Set("")
			pruned = true
		}
	}
	if activeChat != "" {
		if !st.activeChatExistsInCatalog(activeWS, wsValid, activeChat, wsByID) {
			st.ActiveChatSessionID.Set("")
			pruned = true
		}
	}
	if pruned {
		st.setPointerNavTarget("")
	}
}

func (st *State) activeChatExistsInCatalog(
	activeWS string,
	wsValid bool,
	sessionID string,
	wsByID map[string]rpcv1.Workspace,
) bool {
	if activeWS != "" && !wsValid {
		return false
	}
	hasSessionInWS := func(ws rpcv1.Workspace) bool {
		for _, sess := range ws.ChatSessions {
			if strings.TrimSpace(sess.SessionID) == sessionID {
				return true
			}
		}
		return false
	}
	if wsValid {
		if hasSessionInWS(wsByID[activeWS]) {
			return true
		}
	} else {
		for _, ws := range wsByID {
			if hasSessionInWS(ws) {
				return true
			}
		}
	}
	if st.OpenChats == nil {
		return false
	}
	for _, sess := range st.OpenChats.Peek() {
		if strings.TrimSpace(sess.SessionID) != sessionID {
			continue
		}
		wsID := strings.TrimSpace(sess.WorkspaceID)
		if wsValid {
			if wsID == activeWS {
				return true
			}
			continue
		}
		if _, ok := wsByID[wsID]; ok {
			return true
		}
	}
	return false
}

func (st *State) SetSSHCandidates(candidates []rpcv1.SSHConfigCandidate) {
	if st == nil || st.SSHCandidates == nil {
		return
	}
	cp := make([]rpcv1.SSHConfigCandidate, len(candidates))
	for i, c := range candidates {
		c.Config.SSHOptions = append([]string(nil), c.Config.SSHOptions...)
		cp[i] = c
	}
	st.SSHCandidates.Set(cp)
}

func (st *State) SetActiveProject(projectID string) {
	if st == nil || st.ActiveProjectID == nil {
		return
	}
	st.ActiveProjectID.Set(strings.TrimSpace(projectID))
}

func (st *State) SetActiveWorkspace(workspaceID string) {
	if st == nil || st.ActiveWorkspaceID == nil {
		return
	}
	st.ActiveWorkspaceID.Set(workspaceID)
	if workspaceID != "" {
		if ws, ok := st.WorkspaceByID(workspaceID); ok && ws.ProjectID != "" {
			st.SetActiveProject(ws.ProjectID)
		}
	}
}

func (st *State) SetActiveChatSession(sessionID string) {
	if st == nil || st.ActiveChatSessionID == nil {
		return
	}
	st.ActiveChatSessionID.Set(sessionID)
}

func pointerNavKey(workspaceID, sessionID string) string {
	return workspaceID + "\x00" + sessionID
}

func (st *State) setPointerNavTarget(target string) {
	st.pointerNavMu.Lock()
	st.pointerNavTarget = target
	st.pointerNavMu.Unlock()
}

// ConsumePointerNav reports and clears a pending pointer-driven slide for (workspaceID, sessionID).
func (st *State) ConsumePointerNav(workspaceID, sessionID string) bool {
	if st == nil {
		return false
	}
	want := pointerNavKey(workspaceID, sessionID)
	st.pointerNavMu.Lock()
	ok := st.pointerNavTarget != "" && st.pointerNavTarget == want
	if ok {
		st.pointerNavTarget = ""
	}
	st.pointerNavMu.Unlock()
	return ok
}

// SelectByPointer activates a workspace/chat from a pointer click so the active highlight glides once.
func (st *State) SelectByPointer(workspaceID, sessionID string) {
	if st == nil {
		return
	}
	curWS := ""
	if st.ActiveWorkspaceID != nil {
		curWS = st.ActiveWorkspaceID.Peek()
	}
	curChat := ""
	if st.ActiveChatSessionID != nil {
		curChat = st.ActiveChatSessionID.Peek()
	}
	effectiveWS := workspaceID
	if effectiveWS == "" {
		effectiveWS = curWS
	}
	changed := (workspaceID != "" && curWS != workspaceID) || curChat != sessionID
	if changed {
		st.setPointerNavTarget(pointerNavKey(effectiveWS, sessionID))
	}
	if workspaceID != "" {
		st.SetActiveWorkspace(workspaceID)
	}
	st.SetActiveChatSession(sessionID)
}

// SyncActiveBinding updates active selection from tabs/keyboard, disabling glide when changed.
func (st *State) SyncActiveBinding(workspaceID, sessionID string) {
	if st == nil {
		return
	}
	changed := (workspaceID != "" && st.ActiveWorkspaceID != nil && st.ActiveWorkspaceID.Peek() != workspaceID) ||
		(st.ActiveChatSessionID != nil && st.ActiveChatSessionID.Peek() != sessionID)
	if changed {
		st.setPointerNavTarget("")
	}
	if workspaceID != "" {
		st.SetActiveWorkspace(workspaceID)
	}
	st.SetActiveChatSession(sessionID)
}

func (st *State) OpenAddProject(envID, mode, bindProjectID string) {
	if st == nil {
		return
	}
	if strings.TrimSpace(envID) == "" {
		envID = coreprojects.EnvLocalID
	}
	if strings.TrimSpace(mode) == "" {
		mode = AddModeBrowse
	}
	if st.NewWorkspaceOpen != nil && st.NewWorkspaceOpen.Peek() {
		st.NewWorkspaceOpen.Set(false)
		if st.returnDialog != nil {
			st.returnDialog.Set("new_workspace")
		}
	}
	st.AddProjectEnvID.Set(envID)
	st.AddProjectMode.Set(mode)
	st.AddProjectBindID.Set(strings.TrimSpace(bindProjectID))
	st.AddProjectOpen.Set(true)
}

func (st *State) CloseAddProject() {
	if st == nil {
		return
	}
	st.AddProjectOpen.Set(false)
	if st.returnDialog != nil && st.returnDialog.Peek() == "new_workspace" {
		st.returnDialog.Set("")
		st.NewWorkspaceOpen.Set(true)
	}
}

func (st *State) OpenNewWorkspace(projectID, envID string) {
	if st == nil {
		return
	}
	st.NewWorkspaceProjectID.Set(strings.TrimSpace(projectID))
	st.NewWorkspaceEnvID.Set(strings.TrimSpace(envID))
	st.NewWorkspaceOpen.Set(true)
}

func (st *State) OpenSSHHostDialog() {
	if st == nil || st.SSHHostDialogOpen == nil {
		return
	}
	if st.AddProjectOpen != nil && st.AddProjectOpen.Peek() {
		st.AddProjectOpen.Set(false)
		if st.returnDialog != nil {
			st.returnDialog.Set("add_project")
		}
	} else if st.NewWorkspaceOpen != nil && st.NewWorkspaceOpen.Peek() {
		st.NewWorkspaceOpen.Set(false)
		if st.returnDialog != nil {
			st.returnDialog.Set("new_workspace")
		}
	}
	st.SSHHostDialogOpen.Set(true)
}

func (st *State) CloseSSHHostDialog() {
	if st == nil || st.SSHHostDialogOpen == nil {
		return
	}
	st.SSHHostDialogOpen.Set(false)
	if st.returnDialog == nil {
		return
	}
	switch st.returnDialog.Peek() {
	case "add_project":
		st.returnDialog.Set("")
		st.AddProjectOpen.Set(true)
	case "new_workspace":
		st.returnDialog.Set("")
		st.NewWorkspaceOpen.Set(true)
	}
}

func (st *State) OpenRenameChat(projectID, workspaceID, sessionID, currentTitle string) {
	if st == nil || st.RenameChatOpen == nil {
		return
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return
	}
	if st.RenameChatProjectID != nil {
		st.RenameChatProjectID.Set(strings.TrimSpace(projectID))
	}
	if st.RenameChatWorkspaceID != nil {
		st.RenameChatWorkspaceID.Set(strings.TrimSpace(workspaceID))
	}
	if st.RenameChatSessionID != nil {
		st.RenameChatSessionID.Set(sid)
	}
	if st.RenameChatInitialTitle != nil {
		st.RenameChatInitialTitle.Set(strings.TrimSpace(currentTitle))
	}
	if st.RenameChatError != nil {
		st.RenameChatError.Set("")
	}
	st.RenameChatOpen.Set(true)
}

func (st *State) CloseRenameChat() {
	if st == nil || st.RenameChatOpen == nil {
		return
	}
	st.RenameChatOpen.Set(false)
	if st.RenameChatError != nil {
		st.RenameChatError.Set("")
	}
}

func (st *State) OpenResumeHarness(projectID, workspaceID string) {
	if st == nil || st.ResumeHarnessOpen == nil {
		return
	}
	wsID := strings.TrimSpace(workspaceID)
	if wsID == "" {
		return
	}
	if st.ResumeHarnessProjectID != nil {
		st.ResumeHarnessProjectID.Set(strings.TrimSpace(projectID))
	}
	if st.ResumeHarnessWorkspaceID != nil {
		st.ResumeHarnessWorkspaceID.Set(wsID)
	}
	st.ResumeHarnessOpen.Set(true)
}

func (st *State) CloseResumeHarness() {
	if st == nil || st.ResumeHarnessOpen == nil {
		return
	}
	st.ResumeHarnessOpen.Set(false)
}

// UpdateChatSessionTitle updates a session's cached title in Catalog and OpenChats without changing selection.
func (st *State) UpdateChatSessionTitle(sessionID, title string) bool {
	if st == nil {
		return false
	}
	sid := strings.TrimSpace(sessionID)
	cleanTitle := strings.TrimSpace(title)
	if sid == "" || cleanTitle == "" {
		return false
	}
	updated := false
	if st.Catalog != nil {
		snap := st.Catalog.Peek()
		catalogChanged := false
		for i := range snap.Workspaces {
			for j := range snap.Workspaces[i].ChatSessions {
				if strings.TrimSpace(snap.Workspaces[i].ChatSessions[j].SessionID) == sid &&
					snap.Workspaces[i].ChatSessions[j].Title != cleanTitle {
					catalogChanged = true
					break
				}
			}
			if catalogChanged {
				break
			}
		}
		if catalogChanged {
			cloned := cloneCatalogSnapshot(snap)
			for i := range cloned.Workspaces {
				for j := range cloned.Workspaces[i].ChatSessions {
					if strings.TrimSpace(cloned.Workspaces[i].ChatSessions[j].SessionID) == sid {
						cloned.Workspaces[i].ChatSessions[j].Title = cleanTitle
					}
				}
			}
			st.Catalog.Set(cloned)
			updated = true
		}
	}
	if st.OpenChats != nil {
		open := st.OpenChats.Peek()
		openChanged := false
		for i := range open {
			if strings.TrimSpace(open[i].SessionID) == sid && open[i].Title != cleanTitle {
				openChanged = true
				break
			}
		}
		if openChanged {
			cp := append([]rpcv1.ChatSessionSummary(nil), open...)
			for i := range cp {
				if strings.TrimSpace(cp[i].SessionID) == sid {
					cp[i].Title = cleanTitle
				}
			}
			st.OpenChats.Set(cp)
			updated = true
		}
	}
	return updated
}

func (st *State) notifyCollapseChange() {
	if st != nil && st.OnCollapseChange != nil {
		st.OnCollapseChange()
	}
}

func (st *State) ToggleSectionCollapsed() {
	if st == nil || st.SectionCollapsed == nil {
		return
	}
	st.SectionCollapsed.Set(!st.SectionCollapsed.Peek())
	st.notifyCollapseChange()
}

func (st *State) ToggleProjectCollapsed(projectID string) {
	if st == nil || st.CollapsedProjects == nil || projectID == "" {
		return
	}
	st.CollapsedProjects.Toggle(projectID)
	st.notifyCollapseChange()
}

func (st *State) CollapseAllProjects() {
	if st == nil || st.Catalog == nil || st.CollapsedProjects == nil {
		return
	}
	changed := false
	for _, p := range st.Catalog.Peek().Projects {
		if st.CollapsedProjects.Set(p.ID, true) {
			changed = true
		}
	}
	if changed {
		st.notifyCollapseChange()
	}
}

func (st *State) ExpandAllProjects() {
	if st == nil || st.CollapsedProjects == nil {
		return
	}
	if st.CollapsedProjects.Clear() {
		st.notifyCollapseChange()
	}
}

// AllProjectsCollapsed reports reactively whether every visible project is collapsed.
func (st *State) AllProjectsCollapsed() bool {
	if st == nil || st.Catalog == nil || st.CollapsedProjects == nil {
		return false
	}
	showHidden := st.ShowHidden != nil && st.ShowHidden.Get()
	visible := 0
	for _, p := range st.Catalog.Get().Projects {
		if !showHidden && isProjectHidden(p) {
			continue
		}
		visible++
		if !st.CollapsedProjects.Has(p.ID) {
			return false
		}
	}
	return visible > 0
}

// ProjectByID looks up a project in the current catalog snapshot without tracking.
func (st *State) ProjectByID(projectID string) (rpcv1.Project, bool) {
	if st == nil || st.Catalog == nil {
		return rpcv1.Project{}, false
	}
	for _, p := range st.Catalog.Peek().Projects {
		if p.ID == projectID {
			return p, true
		}
	}
	return rpcv1.Project{}, false
}

// WorkspaceByID looks up a workspace in the current catalog snapshot without tracking.
func (st *State) WorkspaceByID(workspaceID string) (rpcv1.Workspace, bool) {
	if st == nil || st.Catalog == nil {
		return rpcv1.Workspace{}, false
	}
	for _, ws := range st.Catalog.Peek().Workspaces {
		if ws.ID == workspaceID {
			return ws, true
		}
	}
	return rpcv1.Workspace{}, false
}

// EnvironmentByID looks up a runtime environment in the current catalog snapshot without tracking.
func (st *State) EnvironmentByID(envID string) (rpcv1.Environment, bool) {
	if st == nil || st.Catalog == nil {
		return rpcv1.Environment{}, false
	}
	for _, env := range st.Catalog.Peek().Environments {
		if env.ID == envID {
			return env, true
		}
	}
	return rpcv1.Environment{}, false
}

// HostSetupFor finds the host setup binding projectID on envID without tracking.
func (st *State) HostSetupFor(projectID, envID string) (rpcv1.ProjectHostSetup, bool) {
	if st == nil || st.Catalog == nil {
		return rpcv1.ProjectHostSetup{}, false
	}
	for _, hs := range st.Catalog.Peek().HostSetups {
		if hs.ProjectID == projectID && hs.EnvID == envID {
			return hs, true
		}
	}
	return rpcv1.ProjectHostSetup{}, false
}

// VisibleRows computes the current flattened 3-level rows reactively for ui.List.
func (st *State) VisibleRows() []Row {
	if st == nil || st.Catalog == nil {
		return nil
	}
	snap := st.Catalog.Get()
	showHidden := st.ShowHidden != nil && st.ShowHidden.Get()
	groupMode := GroupByProject
	if st.GroupMode != nil && st.GroupMode.Get() != "" {
		groupMode = st.GroupMode.Get()
	}
	sortMode := SortByRecent
	if st.SortMode != nil && st.SortMode.Get() != "" {
		sortMode = st.SortMode.Get()
	}
	now := st.now()

	envByID := make(map[string]rpcv1.Environment, len(snap.Environments))
	for _, env := range snap.Environments {
		envByID[env.ID] = env
	}

	projects := make([]rpcv1.Project, 0, len(snap.Projects))
	projByID := make(map[string]rpcv1.Project, len(snap.Projects))
	for _, proj := range snap.Projects {
		if !showHidden && isProjectHidden(proj) {
			continue
		}
		projects = append(projects, proj)
		projByID[proj.ID] = proj
	}

	openByWS := openChatsByWorkspace(st.OpenChats)
	wsByProj := make(map[string][]rpcv1.Workspace, len(projects))
	distinctEnvs := make(map[string]struct{})
	for _, ws := range snap.Workspaces {
		if ws.ArchivedAt != nil && strings.TrimSpace(*ws.ArchivedAt) != "" {
			continue
		}
		if _, ok := projByID[ws.ProjectID]; !ok {
			continue
		}
		ws.ChatSessions = mergeWorkspaceChatSessions(ws.ChatSessions, openByWS, ws.ID)
		wsByProj[ws.ProjectID] = append(wsByProj[ws.ProjectID], ws)
		distinctEnvs[ws.EnvID] = struct{}{}
	}
	mixedEnvs := len(distinctEnvs) > 1

	latestByProj := make(map[string]time.Time, len(projects))
	for pid, list := range wsByProj {
		sortWorkspaces(list)
		for _, ws := range list {
			if ts := parseTimestamp(ws.LastActivityAt); ts.After(latestByProj[pid]) {
				latestByProj[pid] = ts
			}
		}
		wsByProj[pid] = list
	}

	if groupMode == GroupByStatus {
		return buildStatusGroupedRows(projects, projByID, wsByProj, envByID, mixedEnvs, now)
	}

	sortProjects(projects, sortMode, latestByProj)

	rows := make([]Row, 0, len(projects)+len(snap.Workspaces)*2)
	for i, proj := range projects {
		wsList := wsByProj[proj.ID]
		collapsed := st.CollapsedProjects != nil && st.CollapsedProjects.Has(proj.ID)
		rows = append(rows, Row{
			Kind:           RowProject,
			Key:            "project:" + proj.ID,
			ProjectID:      proj.ID,
			ProjectKind:    proj.Kind,
			IconKind:       proj.IconKind,
			IconValue:      proj.IconValue,
			BadgeColor:     proj.BadgeColor,
			Title:          proj.DisplayName,
			Hidden:         isProjectHidden(proj),
			IsFirst:        i == 0,
			WorkspaceCount: len(wsList),
		})
		if collapsed {
			continue
		}
		for _, ws := range wsList {
			rows = append(rows, makeWorktreeRow(proj, ws, envByID, mixedEnvs, now))
			for _, sess := range ws.ChatSessions {
				if strings.TrimSpace(sess.SessionID) == "" {
					continue
				}
				rows = append(rows, makeAgentRow(proj, ws, sess, now))
			}
		}
	}
	return rows
}

// ActivityRows reactively returns attention-requiring L3 agent rows across visible workspaces.
func (st *State) ActivityRows() []Row {
	if st == nil || st.Catalog == nil {
		return nil
	}
	snap := st.Catalog.Get()
	showHidden := st.ShowHidden != nil && st.ShowHidden.Get()
	now := st.now()

	projByID := make(map[string]rpcv1.Project, len(snap.Projects))
	for _, p := range snap.Projects {
		if !showHidden && isProjectHidden(p) {
			continue
		}
		projByID[p.ID] = p
	}

	openByWS := openChatsByWorkspace(st.OpenChats)
	type activityItem struct {
		row      Row
		priority int
		updated  time.Time
	}
	var items []activityItem
	for _, ws := range snap.Workspaces {
		if ws.ArchivedAt != nil && strings.TrimSpace(*ws.ArchivedAt) != "" {
			continue
		}
		proj, ok := projByID[ws.ProjectID]
		if !ok {
			continue
		}
		for _, sess := range mergeWorkspaceChatSessions(ws.ChatSessions, openByWS, ws.ID) {
			if strings.TrimSpace(sess.SessionID) == "" {
				continue
			}
			prio := activityPriority(sess.Status, sess.Unread)
			if prio == 0 {
				continue
			}
			row := makeAgentRow(proj, ws, sess, now)
			row.Key = "activity:" + sess.SessionID
			row.Subtitle = proj.DisplayName + " / " + workspaceDisplayTitle(proj, ws)
			items = append(items, activityItem{
				row:      row,
				priority: prio,
				updated:  parseTimestamp(sess.UpdatedAt),
			})
		}
	}

	sort.SliceStable(items, func(i, j int) bool {
		if items[i].priority != items[j].priority {
			return items[i].priority > items[j].priority
		}
		if !items[i].updated.Equal(items[j].updated) {
			return items[i].updated.After(items[j].updated)
		}
		return items[i].row.SessionID < items[j].row.SessionID
	})

	rows := make([]Row, len(items))
	for i, it := range items {
		rows[i] = it.row
	}
	return rows
}

// AttentionCount returns the reactive count of Activity items requiring attention.
func (st *State) AttentionCount() int {
	if st == nil || st.Catalog == nil {
		return 0
	}
	snap := st.Catalog.Get()
	showHidden := st.ShowHidden != nil && st.ShowHidden.Get()
	visibleProj := make(map[string]struct{}, len(snap.Projects))
	for _, p := range snap.Projects {
		if !showHidden && isProjectHidden(p) {
			continue
		}
		visibleProj[p.ID] = struct{}{}
	}
	openByWS := openChatsByWorkspace(st.OpenChats)
	count := 0
	for _, ws := range snap.Workspaces {
		if ws.ArchivedAt != nil && strings.TrimSpace(*ws.ArchivedAt) != "" {
			continue
		}
		if _, ok := visibleProj[ws.ProjectID]; !ok {
			continue
		}
		for _, sess := range mergeWorkspaceChatSessions(ws.ChatSessions, openByWS, ws.ID) {
			if strings.TrimSpace(sess.SessionID) == "" {
				continue
			}
			if activityPriority(sess.Status, sess.Unread) > 0 {
				count++
			}
		}
	}
	return count
}

func EnvBadgeLabel(env rpcv1.Environment) string {
	switch env.Kind {
	case coreprojects.EnvKindWSL:
		if strings.TrimSpace(env.WSLDistro) != "" {
			return env.WSLDistro
		}
		if strings.TrimSpace(env.Label) != "" {
			return env.Label
		}
		return "WSL"
	case coreprojects.EnvKindSSH:
		if strings.TrimSpace(env.Label) != "" {
			return env.Label
		}
		if env.SSHConfig != nil && strings.TrimSpace(env.SSHConfig.Host) != "" {
			return env.SSHConfig.Host
		}
		return "SSH"
	default:
		if strings.TrimSpace(env.Label) != "" {
			return env.Label
		}
		switch runtime.GOOS {
		case "windows":
			return "Local Windows"
		case "darwin":
			return "Local macOS"
		default:
			return "Local Linux"
		}
	}
}

func CompactPathTail(dir string) string {
	slash := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(dir), `\`, "/"), "/")
	if slash == "" {
		return ""
	}
	base := path.Base(slash)
	parent := path.Base(path.Dir(slash))
	if parent == "" || parent == "." || parent == "/" || parent == base {
		return base
	}
	return parent + "/" + base
}

var (
	relMinLabels  [60]string
	relHourLabels [24]string
	relDayLabels  [32]string
)

func init() {
	fillSuffixLabels(relMinLabels[:], "m")
	fillSuffixLabels(relHourLabels[:], "h")
	fillSuffixLabels(relDayLabels[:], "d")
}

func fillSuffixLabels(dst []string, suffix string) {
	for i := range dst {
		dst[i] = strconv.Itoa(i) + suffix
	}
}

func RelativeTime(t, now time.Time) string {
	if t.IsZero() {
		return ""
	}
	diff := now.Sub(t)
	if diff < 0 {
		diff = 0
	}
	mins := int(diff / time.Minute)
	switch {
	case mins < 1:
		return "now"
	case mins < 60:
		return relMinLabels[mins]
	case mins < 1440:
		return relHourLabels[mins/60]
	default:
		days := mins / 1440
		if days < len(relDayLabels) {
			return relDayLabels[days]
		}
		return strconv.Itoa(days) + "d"
	}
}

func buildStatusGroupedRows(
	projects []rpcv1.Project,
	projByID map[string]rpcv1.Project,
	wsByProj map[string][]rpcv1.Workspace,
	envByID map[string]rpcv1.Environment,
	mixedEnvs bool,
	now time.Time,
) []Row {
	type bucket struct {
		key   string
		title string
		list  []rpcv1.Workspace
	}
	buckets := []bucket{
		{key: "attention", title: "Needs attention"},
		{key: "running", title: "Running"},
		{key: "pinned", title: "Pinned"},
		{key: "recent", title: "Recent"},
	}
	for _, proj := range projects {
		for _, ws := range wsByProj[proj.ID] {
			status := aggregateWorkspaceStatus(ws)
			switch {
			case status == "needs_approval" || status == "failed" || ws.Unread:
				buckets[0].list = append(buckets[0].list, ws)
			case status == "running":
				buckets[1].list = append(buckets[1].list, ws)
			case ws.Pinned:
				buckets[2].list = append(buckets[2].list, ws)
			default:
				buckets[3].list = append(buckets[3].list, ws)
			}
		}
	}

	var rows []Row
	for _, b := range buckets {
		if len(b.list) == 0 {
			continue
		}
		sortWorkspaces(b.list)
		rows = append(rows, Row{
			Kind:           RowStatusHeader,
			Key:            "status:" + b.key,
			Title:          b.title,
			IsFirst:        len(rows) == 0,
			WorkspaceCount: len(b.list),
		})
		for _, ws := range b.list {
			proj := projByID[ws.ProjectID]
			rows = append(rows, makeWorktreeRow(proj, ws, envByID, mixedEnvs, now))
			for _, sess := range ws.ChatSessions {
				if strings.TrimSpace(sess.SessionID) == "" {
					continue
				}
				rows = append(rows, makeAgentRow(proj, ws, sess, now))
			}
		}
	}
	return rows
}

func makeWorktreeRow(
	proj rpcv1.Project,
	ws rpcv1.Workspace,
	envByID map[string]rpcv1.Environment,
	mixedEnvs bool,
	now time.Time,
) Row {
	env, ok := envByID[ws.EnvID]
	if !ok {
		env = rpcv1.Environment{ID: ws.EnvID, Kind: coreprojects.EnvKindLocal}
	}
	status := aggregateWorkspaceStatus(ws)
	unread := ws.Unread
	for _, sess := range ws.ChatSessions {
		if sess.Unread {
			unread = true
			break
		}
	}
	title := workspaceDisplayTitle(proj, ws)
	showEnvBadge := mixedEnvs || env.Kind != coreprojects.EnvKindLocal
	subtitle := strings.TrimSpace(ws.Branch)
	if proj.Kind == coreprojects.ProjectKindFolder || subtitle == "" {
		if !showEnvBadge && strings.EqualFold(compactPathBase(ws.Path), title) {
			subtitle = ""
		} else {
			subtitle = CompactPathTail(ws.Path)
			if strings.EqualFold(subtitle, title) {
				subtitle = ""
			}
		}
	} else if !showEnvBadge && strings.EqualFold(subtitle, title) {
		subtitle = ""
	}
	return Row{
		Kind:         RowWorktree,
		Key:          "workspace:" + ws.ID,
		ProjectID:    proj.ID,
		WorkspaceID:  ws.ID,
		EnvKind:      env.Kind,
		EnvLabel:     EnvBadgeLabel(env),
		ProjectKind:  proj.Kind,
		BadgeColor:   proj.BadgeColor,
		Title:        title,
		Subtitle:     subtitle,
		Path:         ws.Path,
		Status:       status,
		RelativeAge:  RelativeTime(parseTimestamp(ws.LastActivityAt), now),
		IsMain:       ws.IsMain,
		Pinned:       ws.Pinned,
		Unread:       unread,
		ShowEnvBadge: showEnvBadge,
	}
}

// IsGenericChatTitle reports whether title is empty or a generic untitled chat placeholder.
func IsGenericChatTitle(title string) bool {
	clean := strings.TrimSpace(title)
	return clean == "" || strings.EqualFold(clean, "chat") || clean == "对话"
}

// IsRedundantWorkspaceChatTitle reports whether title is generic or duplicates "project · workspace".
func IsRedundantWorkspaceChatTitle(proj rpcv1.Project, ws rpcv1.Workspace, title string) bool {
	clean := strings.TrimSpace(title)
	if IsGenericChatTitle(clean) {
		return true
	}
	wsTitle := workspaceDisplayTitle(proj, ws)
	return proj.DisplayName != "" && wsTitle != "" &&
		strings.EqualFold(clean, proj.DisplayName+" \u00b7 "+wsTitle)
}

func makeAgentRow(proj rpcv1.Project, ws rpcv1.Workspace, sess rpcv1.ChatSessionSummary, now time.Time) Row {
	title := strings.TrimSpace(sess.Title)
	hasCustomTitle := !IsRedundantWorkspaceChatTitle(proj, ws, title)
	if !hasCustomTitle {
		title = chatui.AgentDisplayName(sess.Agent) + " chat"
	}
	return Row{
		Kind:           RowAgent,
		Key:            "agent:" + ws.ID + ":" + sess.SessionID,
		ProjectID:      proj.ID,
		WorkspaceID:    ws.ID,
		SessionID:      sess.SessionID,
		BadgeColor:     proj.BadgeColor,
		Title:          title,
		Agent:          strings.ToLower(strings.TrimSpace(sess.Agent)),
		Status:         normalizeStatus(sess.Status),
		Unread:         sess.Unread,
		RelativeAge:    RelativeTime(parseTimestamp(sess.UpdatedAt), now),
		HasCustomTitle: hasCustomTitle,
	}
}

func workspaceDisplayTitle(proj rpcv1.Project, ws rpcv1.Workspace) string {
	if s := strings.TrimSpace(ws.DisplayName); s != "" {
		return s
	}
	if b := strings.TrimSpace(ws.Branch); b != "" {
		return b
	}
	if base := compactPathBase(ws.Path); base != "" {
		return base
	}
	return proj.DisplayName
}

func compactPathBase(dir string) string {
	slash := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(dir), `\`, "/"), "/")
	if slash == "" {
		return ""
	}
	base := path.Base(slash)
	if base == "." || base == "/" {
		return ""
	}
	return base
}

func aggregateWorkspaceStatus(ws rpcv1.Workspace) string {
	best := ""
	bestRank := 0
	for _, sess := range ws.ChatSessions {
		st := normalizeStatus(sess.Status)
		rank := worktreeStatusRank(st)
		if rank > bestRank {
			bestRank = rank
			best = st
		}
	}
	return best
}

func normalizeStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "running", "streaming", "working", "in_progress":
		return "running"
	case "needs_approval", "waiting_approval", "approval", "needs_you":
		return "needs_approval"
	case "failed", "error":
		return "failed"
	case "completed", "done":
		return "completed"
	default:
		return "idle"
	}
}

func worktreeStatusRank(status string) int {
	switch status {
	case "running":
		return 4
	case "needs_approval":
		return 3
	case "failed":
		return 2
	default:
		return 0
	}
}

func activityPriority(status string, unread bool) int {
	switch normalizeStatus(status) {
	case "needs_approval":
		return 4
	case "failed":
		return 3
	case "running":
		return 2
	default:
		if unread {
			return 1
		}
		return 0
	}
}

func sortProjects(list []rpcv1.Project, mode string, latest map[string]time.Time) {
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		switch mode {
		case SortByName:
			la, lb := strings.ToLower(a.DisplayName), strings.ToLower(b.DisplayName)
			if la != lb {
				return la < lb
			}
		case SortByManual:
			if a.ManualOrder != b.ManualOrder {
				return a.ManualOrder < b.ManualOrder
			}
		default:
			ta, tb := latest[a.ID], latest[b.ID]
			if !ta.Equal(tb) {
				return ta.After(tb)
			}
			if a.ManualOrder != b.ManualOrder {
				return a.ManualOrder < b.ManualOrder
			}
		}
		if a.CreatedAt != b.CreatedAt {
			return a.CreatedAt < b.CreatedAt
		}
		return a.ID < b.ID
	})
}

func compareBoolDesc(a, b bool) int {
	if a == b {
		return 0
	}
	if a {
		return -1
	}
	return 1
}

func sortWorkspaces(list []rpcv1.Workspace) {
	if len(list) <= 1 {
		return
	}
	type indexedWS struct {
		ws rpcv1.Workspace
		ts time.Time
	}
	buf := make([]indexedWS, len(list))
	for i, ws := range list {
		buf[i] = indexedWS{ws: ws, ts: parseTimestamp(ws.LastActivityAt)}
	}
	slices.SortStableFunc(buf, func(a, b indexedWS) int {
		return cmp.Or(
			compareBoolDesc(a.ws.Pinned, b.ws.Pinned),
			compareBoolDesc(a.ws.IsMain, b.ws.IsMain),
			b.ts.Compare(a.ts),
			strings.Compare(a.ws.ID, b.ws.ID),
		)
	})
	for i := range buf {
		list[i] = buf[i].ws
	}
}

func isProjectHidden(p rpcv1.Project) bool {
	return p.HiddenAt != nil && strings.TrimSpace(*p.HiddenAt) != ""
}

func parseDigits2(s string, off int) (int, bool) {
	a, b := s[off]-'0', s[off+1]-'0'
	if a > 9 || b > 9 {
		return 0, false
	}
	return int(a)*10 + int(b), true
}

func parseRFC3339UTC(s string) (time.Time, bool) {
	if len(s) < 20 || s[4] != '-' || s[7] != '-' || (s[10] != 'T' && s[10] != 't') ||
		s[13] != ':' || s[16] != ':' || (s[len(s)-1] != 'Z' && s[len(s)-1] != 'z') {
		return time.Time{}, false
	}
	y1, ok1 := parseDigits2(s, 0)
	y2, ok2 := parseDigits2(s, 2)
	mon, ok3 := parseDigits2(s, 5)
	day, ok4 := parseDigits2(s, 8)
	hr, ok5 := parseDigits2(s, 11)
	mn, ok6 := parseDigits2(s, 14)
	sec, ok7 := parseDigits2(s, 17)
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || !ok6 || !ok7 ||
		mon < 1 || mon > 12 || day < 1 || day > 31 || hr > 23 || mn > 59 || sec > 59 {
		return time.Time{}, false
	}
	nsec := 0
	if len(s) > 20 {
		frac := s[20 : len(s)-1]
		if s[19] != '.' || len(frac) == 0 || len(frac) > 9 {
			return time.Time{}, false
		}
		for i, mult := 0, 100_000_000; i < len(frac); i, mult = i+1, mult/10 {
			d := frac[i] - '0'
			if d > 9 {
				return time.Time{}, false
			}
			nsec += int(d) * mult
		}
	}
	t := time.Date(y1*100+y2, time.Month(mon), day, hr, mn, sec, nsec, time.UTC)
	if int(t.Month()) != mon || t.Day() != day {
		return time.Time{}, false
	}
	return t, true
}

func parseTimestamp(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}
	}
	if ts, ok := parseRFC3339UTC(s); ok {
		return ts
	}
	if ts, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return ts.UTC()
	}
	if ts, err := time.Parse(time.RFC3339, s); err == nil {
		return ts.UTC()
	}
	return time.Time{}
}

func openChatsByWorkspace(sig *ui.Signal[[]rpcv1.ChatSessionSummary]) map[string][]rpcv1.ChatSessionSummary {
	if sig == nil {
		return nil
	}
	items := sig.Get()
	if len(items) == 0 {
		return nil
	}
	byWS := make(map[string][]rpcv1.ChatSessionSummary, len(items))
	for _, sess := range items {
		wsID := strings.TrimSpace(sess.WorkspaceID)
		if wsID == "" || strings.TrimSpace(sess.SessionID) == "" {
			continue
		}
		byWS[wsID] = append(byWS[wsID], sess)
	}
	return byWS
}

func mergeWorkspaceChatSessions(
	persisted []rpcv1.ChatSessionSummary,
	openByWS map[string][]rpcv1.ChatSessionSummary,
	workspaceID string,
) []rpcv1.ChatSessionSummary {
	extras := openByWS[workspaceID]
	if len(extras) == 0 {
		return persisted
	}
	seen := make(map[string]int, len(persisted)+len(extras))
	merged := make([]rpcv1.ChatSessionSummary, 0, len(persisted)+len(extras))
	for _, sess := range persisted {
		sid := strings.TrimSpace(sess.SessionID)
		if sid == "" {
			continue
		}
		seen[sid] = len(merged)
		merged = append(merged, sess)
	}
	for _, sess := range extras {
		sid := strings.TrimSpace(sess.SessionID)
		if sid == "" {
			continue
		}
		if idx, dup := seen[sid]; dup {
			if IsGenericChatTitle(merged[idx].Title) && !IsGenericChatTitle(sess.Title) {
				merged[idx].Title = sess.Title
			}
			continue
		}
		seen[sid] = len(merged)
		merged = append(merged, sess)
	}
	return merged
}

func cloneCatalogSnapshot(in rpcv1.CatalogSnapshot) rpcv1.CatalogSnapshot {
	out := rpcv1.CatalogSnapshot{
		Environments: make([]rpcv1.Environment, len(in.Environments)),
		Projects:     make([]rpcv1.Project, len(in.Projects)),
		HostSetups:   append([]rpcv1.ProjectHostSetup(nil), in.HostSetups...),
		Workspaces:   make([]rpcv1.Workspace, len(in.Workspaces)),
	}
	for i, env := range in.Environments {
		if env.SSHConfig != nil {
			cfg := *env.SSHConfig
			cfg.SSHOptions = append([]string(nil), cfg.SSHOptions...)
			env.SSHConfig = &cfg
		}
		out.Environments[i] = env
	}
	for i, proj := range in.Projects {
		if proj.HiddenAt != nil {
			v := *proj.HiddenAt
			proj.HiddenAt = &v
		}
		out.Projects[i] = proj
	}
	for i, ws := range in.Workspaces {
		if ws.ArchivedAt != nil {
			v := *ws.ArchivedAt
			ws.ArchivedAt = &v
		}
		if len(ws.ChatSessions) > 0 {
			ws.ChatSessions = append([]rpcv1.ChatSessionSummary(nil), ws.ChatSessions...)
		}
		out.Workspaces[i] = ws
	}
	return out
}
