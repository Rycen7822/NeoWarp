// Package projects implements NeoWarp's headless multi-environment project,
// Git worktree, plain folder workspace, and legacy catalog migration service.
package projects

import (
	"errors"

	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const (
	EnvLocalID = "local"

	EnvKindLocal = "local"
	EnvKindWSL   = "wsl"
	EnvKindSSH   = "ssh"

	ProjectKindGit    = "git"
	ProjectKindFolder = "folder"

	IconKindLetters = "letters"
	IconKindLucide  = "lucide"
	IconKindEmoji   = "emoji"
	IconKindImage   = "image"

	AddModeExisting = "existing"
	AddModeClone    = "clone"
	AddModeCreate   = "create"

	WorkspaceModeUseMain        = "use_main"
	WorkspaceModeNewWorktree    = "new_worktree"
	WorkspaceModeReuseBranch    = "reuse_branch"
	WorkspaceModeFolderInstance = "folder_instance"
)

var (
	ErrNotFound        = errors.New("projects: record not found")
	ErrInvalidArgument = errors.New("projects: invalid argument")
	ErrConflict        = errors.New("projects: resource already exists")
	ErrForbiddenSSH    = errors.New("projects: forbidden ssh option")
	ErrNotGitRepo      = errors.New("projects: project is not a git repository")
)

type SSHConfig = rpcv1.SSHConfig
type Environment = rpcv1.Environment
type SSHConfigCandidate = rpcv1.SSHConfigCandidate
type DirEntry = rpcv1.DirEntry
type Project = rpcv1.Project
type ProjectHostSetup = rpcv1.ProjectHostSetup
type ChatSessionSummary = rpcv1.ChatSessionSummary
type Workspace = rpcv1.Workspace
type CatalogSnapshot = rpcv1.CatalogSnapshot
type WorktreePreview = rpcv1.WorktreePreview
