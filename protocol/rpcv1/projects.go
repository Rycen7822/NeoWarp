package rpcv1

// SSHConfig holds validated OpenSSH connection settings for an SSH runtime environment.
type SSHConfig struct {
	Host         string   `json:"host"`
	User         string   `json:"user,omitempty"`
	Port         int      `json:"port,omitempty"`
	IdentityFile string   `json:"identity_file,omitempty"`
	ProxyJump    string   `json:"proxy_jump,omitempty"`
	ConfigFile   string   `json:"config_file,omitempty"`
	SSHOptions   []string `json:"ssh_options,omitempty"`
}

// Environment describes one Local, WSL 2, or SSH execution environment.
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

// SSHConfigCandidate represents one concrete host entry parsed from ~/.ssh/config.
type SSHConfigCandidate struct {
	Alias        string    `json:"alias"`
	Config       SSHConfig `json:"config"`
	AlreadyAdded bool      `json:"already_added,omitempty"`
}

// DirEntry describes one file or subdirectory returned by env.browseDir.
type DirEntry struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	IsDir bool   `json:"is_dir"`
}

// Project represents a logical Git repository or plain folder project.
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

// ProjectHostSetup binds one project to a root path on a specific runtime environment.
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

// ChatSessionSummary is the L3 Native Chat session projection under a workspace card.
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

// Workspace represents an L2 Git worktree or plain folder workspace card.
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

// CatalogSnapshot is the single-round-trip payload returned by project.catalog.
type CatalogSnapshot struct {
	Environments []Environment      `json:"environments"`
	Projects     []Project          `json:"projects"`
	HostSetups   []ProjectHostSetup `json:"host_setups"`
	Workspaces   []Workspace        `json:"workspaces"`
}

// WorktreePreview summarizes one Git worktree discovered during project.inspect.
type WorktreePreview struct {
	Path     string `json:"path"`
	Branch   string `json:"branch,omitempty"`
	IsMain   bool   `json:"is_main"`
	Detached bool   `json:"detached,omitempty"`
}

// EnvListResult is returned by env.list.
type EnvListResult struct {
	Environments        []Environment        `json:"environments"`
	SSHConfigCandidates []SSHConfigCandidate `json:"ssh_config_candidates,omitempty"`
}

// EnvSSHUpsertParams creates or updates a saved SSH runtime environment.
type EnvSSHUpsertParams struct {
	ID        string    `json:"id,omitempty"`
	Label     string    `json:"label,omitempty"`
	SSHConfig SSHConfig `json:"ssh_config"`
}

// EnvSSHDeleteParams deletes one saved SSH runtime environment by env_id.
type EnvSSHDeleteParams struct {
	EnvID string `json:"env_id"`
}

// EnvSSHDeleteResult confirms deletion of an SSH runtime environment.
type EnvSSHDeleteResult struct {
	OK    bool   `json:"ok"`
	EnvID string `json:"env_id"`
}

// EnvSSHImportConfigParams imports selected or all safe entries from ~/.ssh/config.
type EnvSSHImportConfigParams struct {
	Aliases    []string `json:"aliases,omitempty"`
	ConfigPath string   `json:"config_path,omitempty"`
}

// EnvSSHImportConfigResult reports SSH environments imported from ~/.ssh/config.
type EnvSSHImportConfigResult struct {
	Imported []Environment `json:"imported"`
}

// EnvBrowseDirParams lists directory contents on a Local, WSL 2, or SSH environment.
type EnvBrowseDirParams struct {
	EnvID string `json:"env_id"`
	Path  string `json:"path,omitempty"`
}

// EnvBrowseDirResult returns the resolved directory path and its sorted entries.
type EnvBrowseDirResult struct {
	EnvID   string     `json:"env_id"`
	Path    string     `json:"path"`
	Parent  string     `json:"parent,omitempty"`
	Entries []DirEntry `json:"entries"`
}

// ProjectCatalogParams configures optional hidden/archived inclusion in project.catalog.
type ProjectCatalogParams struct {
	IncludeHidden   bool `json:"include_hidden,omitempty"`
	IncludeArchived bool `json:"include_archived,omitempty"`
}

// ProjectInspectParams inspects a target path on an environment before adding a project.
type ProjectInspectParams struct {
	EnvID string `json:"env_id,omitempty"`
	Path  string `json:"path"`
}

// ProjectInspectResult reports Git detection, worktrees, and duplicate status for a path.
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

// ProjectAddResult returns the created/bound project, host setup, and workspaces.
type ProjectAddResult struct {
	Project       Project          `json:"project"`
	HostSetup     ProjectHostSetup `json:"host_setup"`
	MainWorkspace Workspace        `json:"main_workspace"`
	Workspaces    []Workspace      `json:"workspaces"`
}

// ProjectUpdateParams updates project metadata or rescans external Git worktrees.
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

// ProjectRemoveResult confirms removal of a project record.
type ProjectRemoveResult struct {
	OK        bool   `json:"ok"`
	ProjectID string `json:"project_id"`
}

// WorkspaceBranchesParams queries available branches for a project on an environment.
type WorkspaceBranchesParams struct {
	ProjectID string `json:"project_id"`
	EnvID     string `json:"env_id,omitempty"`
}

// WorkspaceBranchesResult returns the default base branch and existing local branches.
type WorkspaceBranchesResult struct {
	ProjectID     string   `json:"project_id"`
	EnvID         string   `json:"env_id"`
	HostSetupID   string   `json:"host_setup_id"`
	RootPath      string   `json:"root_path"`
	Current       string   `json:"current,omitempty"`
	DefaultBranch string   `json:"default_branch,omitempty"`
	Branches      []string `json:"branches"`
}

// WorkspaceCreateParams creates or reuses an L2 workspace or Git worktree.
type WorkspaceCreateParams struct {
	ProjectID      string `json:"project_id"`
	EnvID          string `json:"env_id,omitempty"`
	Mode           string `json:"mode,omitempty"`
	Name           string `json:"name,omitempty"`
	BaseRef        string `json:"base_ref,omitempty"`
	BranchOverride string `json:"branch_override,omitempty"`
	Path           string `json:"path,omitempty"`
}

// WorkspaceUpdateParams updates workspace card presentation, read/pin state, or archive state.
type WorkspaceUpdateParams struct {
	WorkspaceID   string  `json:"workspace_id"`
	DisplayName   *string `json:"display_name,omitempty"`
	Pinned        *bool   `json:"pinned,omitempty"`
	Unread        *bool   `json:"unread,omitempty"`
	Note          *string `json:"note,omitempty"`
	TouchActivity bool    `json:"touch_activity,omitempty"`
	Archived      *bool   `json:"archived,omitempty"`
}

// WorkspaceRemoveParams removes a workspace record and optionally its linked Git worktree.
type WorkspaceRemoveParams struct {
	WorkspaceID    string `json:"workspace_id"`
	RemoveWorktree bool   `json:"remove_worktree,omitempty"`
	Force          bool   `json:"force,omitempty"`
}

// WorkspaceRemoveResult confirms removal of a workspace record.
type WorkspaceRemoveResult struct {
	OK          bool   `json:"ok"`
	WorkspaceID string `json:"workspace_id"`
}
