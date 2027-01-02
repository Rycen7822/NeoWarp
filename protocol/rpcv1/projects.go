package rpcv1

type SSHConfig struct {
	Host         string   `json:"host"`
	User         string   `json:"user,omitempty"`
	Port         int      `json:"port,omitempty"`
	IdentityFile string   `json:"identity_file,omitempty"`
	ProxyJump    string   `json:"proxy_jump,omitempty"`
	ConfigFile   string   `json:"config_file,omitempty"`
	SSHOptions   []string `json:"ssh_options,omitempty"`
}

type Environment struct {
	ID             string     `json:"id"`
	Kind           string     `json:"kind"`
	Label          string     `json:"label"`
	WSLDistro      string     `json:"wsl_distro,omitempty"`
	WSLState       string     `json:"wsl_state,omitempty"`
	WSLDefault     bool       `json:"wsl_default,omitempty"`
	SSHConfig      *SSHConfig `json:"ssh_config,omitempty"`
	AutoDiscovered bool       `json:"auto_discovered,omitempty"`
	CreatedAt      string     `json:"created_at,omitempty"`
	UpdatedAt      string     `json:"updated_at,omitempty"`
}

type SSHConfigCandidate struct {
	Alias        string    `json:"alias"`
	Config       SSHConfig `json:"config"`
	AlreadyAdded bool      `json:"already_added,omitempty"`
}

type DirEntry struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	IsDir bool   `json:"is_dir"`
}

type Project struct {
	ID          string  `json:"id"`
	DisplayName string  `json:"display_name"`
	Kind        string  `json:"kind"`
	IconKind    string  `json:"icon_kind"`
	IconValue   string  `json:"icon_value"`
	BadgeColor  string  `json:"badge_color"`
	ManualOrder int     `json:"manual_order"`
	HiddenAt    *string `json:"hidden_at,omitempty"`
	CreatedAt   string  `json:"created_at"`
	UpdatedAt   string  `json:"updated_at"`
}

type ProjectHostSetup struct {
	ID               string `json:"id"`
	ProjectID        string `json:"project_id"`
	EnvID            string `json:"env_id"`
	RootPath         string `json:"root_path"`
	DefaultBaseRef   string `json:"default_base_ref,omitempty"`
	WorktreeBasePath string `json:"worktree_base_path,omitempty"`
	CreatedAt        string `json:"created_at"`
	UpdatedAt        string `json:"updated_at"`
}

type ChatSessionSummary struct {
	SessionID   string `json:"session_id"`
	WorkspaceID string `json:"workspace_id"`
	EnvID       string `json:"env_id"`
	Agent       string `json:"agent"`
	Title       string `json:"title"`
	Status      string `json:"status"`
	UpdatedAt   string `json:"updated_at"`
	Unread      bool   `json:"unread,omitempty"`
}

type Workspace struct {
	ID             string               `json:"id"`
	ProjectID      string               `json:"project_id"`
	HostSetupID    string               `json:"host_setup_id"`
	EnvID          string               `json:"env_id"`
	Path           string               `json:"path"`
	Branch         string               `json:"branch,omitempty"`
	IsMain         bool                 `json:"is_main"`
	DisplayName    string               `json:"display_name,omitempty"`
	Pinned         bool                 `json:"pinned,omitempty"`
	Unread         bool                 `json:"unread,omitempty"`
	Note           string               `json:"note,omitempty"`
	LastActivityAt string               `json:"last_activity_at"`
	CreatedAt      string               `json:"created_at"`
	ArchivedAt     *string              `json:"archived_at,omitempty"`
	ChatSessions   []ChatSessionSummary `json:"chat_sessions,omitempty"`
}

type CatalogSnapshot struct {
	Environments []Environment      `json:"environments"`
	Projects     []Project          `json:"projects"`
	HostSetups   []ProjectHostSetup `json:"host_setups"`
	Workspaces   []Workspace        `json:"workspaces"`
}

type WorktreePreview struct {
	Path     string `json:"path"`
	Branch   string `json:"branch,omitempty"`
	IsMain   bool   `json:"is_main"`
	Detached bool   `json:"detached,omitempty"`
}

type EnvListResult struct {
	Environments        []Environment        `json:"environments"`
	SSHConfigCandidates []SSHConfigCandidate `json:"ssh_config_candidates,omitempty"`
}

type EnvSSHUpsertParams struct {
	ID        string    `json:"id,omitempty"`
	Label     string    `json:"label,omitempty"`
	SSHConfig SSHConfig `json:"ssh_config"`
}

type EnvSSHDeleteParams struct {
	EnvID string `json:"env_id"`
}

type EnvSSHDeleteResult struct {
	OK    bool   `json:"ok"`
	EnvID string `json:"env_id"`
}

// EnvSSHImportConfigParams imports selected or all safe entries from ~/.ssh/config.
type EnvSSHImportConfigParams struct {
	Aliases    []string `json:"aliases,omitempty"`
	ConfigPath string   `json:"config_path,omitempty"`
}

type EnvSSHImportConfigResult struct {
	Imported []Environment `json:"imported"`
}

type EnvBrowseDirParams struct {
	EnvID string `json:"env_id"`
	Path  string `json:"path,omitempty"`
}

type EnvBrowseDirResult struct {
	EnvID   string     `json:"env_id"`
	Path    string     `json:"path"`
	Parent  string     `json:"parent,omitempty"`
	Entries []DirEntry `json:"entries"`
}

type EnvFileOpParams struct {
	EnvID     string `json:"env_id"`
	RootPath  string `json:"root_path"`
	Op        string `json:"op"`
	Path      string `json:"path"`
	NewPath   string `json:"new_path,omitempty"`
	Recursive bool   `json:"recursive,omitempty"`
}

type EnvFileOpResult struct {
	EnvID string `json:"env_id"`
	Path  string `json:"path"`
}

type ProjectCatalogParams struct {
	IncludeHidden   bool `json:"include_hidden,omitempty"`
	IncludeArchived bool `json:"include_archived,omitempty"`
}

type ProjectInspectParams struct {
	EnvID string `json:"env_id,omitempty"`
	Path  string `json:"path"`
}

type ProjectInspectResult struct {
	EnvID             string            `json:"env_id"`
	ResolvedPath      string            `json:"resolved_path"`
	IsGit             bool              `json:"is_git"`
	RepoRoot          string            `json:"repo_root,omitempty"`
	Branch            string            `json:"branch,omitempty"`
	SuggestedName     string            `json:"suggested_name"`
	Worktrees         []WorktreePreview `json:"worktrees,omitempty"`
	AlreadyAdded      bool              `json:"already_added,omitempty"`
	ExistingProjectID string            `json:"existing_project_id,omitempty"`
}

// ProjectAddParams adds a new project or binds an additional environment host setup.
type ProjectAddParams struct {
	Mode          string `json:"mode,omitempty"`
	ProjectID     string `json:"project_id,omitempty"`
	EnvID         string `json:"env_id,omitempty"`
	Path          string `json:"path,omitempty"`
	ParentDir     string `json:"parent_dir,omitempty"`
	RepoURL       string `json:"repo_url,omitempty"`
	Name          string `json:"name,omitempty"`
	Kind          string `json:"kind,omitempty"`
	DefaultBranch string `json:"default_branch,omitempty"`
}

type ProjectAddResult struct {
	Project       Project          `json:"project"`
	HostSetup     ProjectHostSetup `json:"host_setup"`
	MainWorkspace Workspace        `json:"main_workspace"`
	Workspaces    []Workspace      `json:"workspaces"`
}

type ProjectUpdateParams struct {
	ProjectID       string  `json:"project_id"`
	DisplayName     *string `json:"display_name,omitempty"`
	IconKind        *string `json:"icon_kind,omitempty"`
	IconValue       *string `json:"icon_value,omitempty"`
	BadgeColor      *string `json:"badge_color,omitempty"`
	ManualOrder     *int    `json:"manual_order,omitempty"`
	Hidden          *bool   `json:"hidden,omitempty"`
	RescanWorktrees bool    `json:"rescan_worktrees,omitempty"`
}

// ProjectRemoveParams removes a project record without deleting repository files on disk.
type ProjectRemoveParams struct {
	ProjectID string `json:"project_id"`
}

type ProjectRemoveResult struct {
	OK        bool   `json:"ok"`
	ProjectID string `json:"project_id"`
}

type WorkspaceBranchesParams struct {
	ProjectID string `json:"project_id"`
	EnvID     string `json:"env_id,omitempty"`
}

type WorkspaceBranchesResult struct {
	ProjectID     string   `json:"project_id"`
	EnvID         string   `json:"env_id"`
	HostSetupID   string   `json:"host_setup_id"`
	RootPath      string   `json:"root_path"`
	Current       string   `json:"current,omitempty"`
	DefaultBranch string   `json:"default_branch,omitempty"`
	Branches      []string `json:"branches"`
}

type WorkspaceCreateParams struct {
	ProjectID      string `json:"project_id"`
	EnvID          string `json:"env_id,omitempty"`
	Mode           string `json:"mode,omitempty"`
	Name           string `json:"name,omitempty"`
	BaseRef        string `json:"base_ref,omitempty"`
	BranchOverride string `json:"branch_override,omitempty"`
	Path           string `json:"path,omitempty"`
}

type WorkspaceUpdateParams struct {
	WorkspaceID   string  `json:"workspace_id"`
	DisplayName   *string `json:"display_name,omitempty"`
	Pinned        *bool   `json:"pinned,omitempty"`
	Unread        *bool   `json:"unread,omitempty"`
	Note          *string `json:"note,omitempty"`
	TouchActivity bool    `json:"touch_activity,omitempty"`
	Archived      *bool   `json:"archived,omitempty"`
}

type WorkspaceRemoveParams struct {
	WorkspaceID    string `json:"workspace_id"`
	RemoveWorktree bool   `json:"remove_worktree,omitempty"`
	Force          bool   `json:"force,omitempty"`
}

type WorkspaceRemoveResult struct {
	OK          bool   `json:"ok"`
	WorkspaceID string `json:"workspace_id"`
}

type HarnessSessionsListParams struct {
	WorkspaceID  string `json:"workspace_id,omitempty"`
	WorkspaceDir string `json:"workspace_dir,omitempty"`
	EnvID        string `json:"env_id,omitempty"`
	WSLDistro    string `json:"wsl_distro,omitempty"`
	Agent        string `json:"agent,omitempty"`
	Limit        int    `json:"limit,omitempty"`
}

type HarnessSessionSummary struct {
	Agent             string `json:"agent"`
	ProviderSessionID string `json:"provider_session_id"`
	Title             string `json:"title,omitempty"`
	Preview           string `json:"preview,omitempty"`
	CreatedAt         string `json:"created_at,omitempty"`
	UpdatedAt         string `json:"updated_at,omitempty"`
	MessageCount      int    `json:"message_count,omitempty"`
	ExistingSessionID string `json:"existing_session_id,omitempty"`
	WorkspaceDir      string `json:"workspace_dir,omitempty"`
	AccountHome       string `json:"account_home,omitempty"`
}

type HarnessSessionsListResult struct {
	Sessions []HarnessSessionSummary `json:"sessions"`
}
