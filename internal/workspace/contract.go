package workspace

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// This file freezes the P1b workspace contracts shared by the Files, Preview,
// Git Review, LSP, and runner lines. Implementations live in sub-packages
// (internal/workspace/git, internal/workspace/lsp, ...) or in internal/runner.

// HostKind names the execution domain a workspace belongs to. Windows and Linux
// paths never mix: a WSL or remote workspace is always addressed with Linux paths.
type HostKind string

const (
	HostLocal  HostKind = "local"
	HostWSL    HostKind = "wsl"
	HostRemote HostKind = "remote"
)

// Valid reports whether k is one of the frozen host kinds.
func (k HostKind) Valid() bool {
	switch k {
	case HostLocal, HostWSL, HostRemote:
		return true
	}
	return false
}

// HostID is a stable host identifier: "local" for the local machine, the
// distribution name for WSL, and the configured runner ID for remote hosts.
type HostID string

// WorkspaceID is a stable, opaque workspace identifier.
type WorkspaceID string

// Host identifies where a workspace executes.
type Host struct {
	Kind HostKind `json:"kind"`
	ID   HostID   `json:"id"`
	// Distro is the exact WSL distribution name; required for HostWSL, empty otherwise.
	Distro string `json:"distro,omitempty"`
}

// ErrInvalidHost reports a Host that violates the contract.
var ErrInvalidHost = errors.New("workspace: invalid host")

// Validate checks the Host invariants.
func (h Host) Validate() error {
	switch {
	case !h.Kind.Valid():
		return fmt.Errorf("%w: unknown kind %q", ErrInvalidHost, h.Kind)
	case h.ID == "":
		return fmt.Errorf("%w: empty host id", ErrInvalidHost)
	case h.Kind == HostWSL && h.Distro == "":
		return fmt.Errorf("%w: wsl host without distro", ErrInvalidHost)
	case h.Kind != HostWSL && h.Distro != "":
		return fmt.Errorf("%w: distro set on %s host", ErrInvalidHost, h.Kind)
	}
	return nil
}

// Workspace is the persisted, host-scoped workspace identity (ADE §6).
type Workspace struct {
	ID   WorkspaceID `json:"workspace_id"`
	Host Host        `json:"host"`
	// RootURI is a file URI of the root in the host's own path domain
	// (file:///C:/src/app locally, file:///home/me/app inside WSL or remote).
	RootURI string `json:"root_uri"`
	// EnvProfile references the environment profile (exact venv/conda/interpreter paths).
	EnvProfile string `json:"environment_profile,omitempty"`
}

// PathKind classifies a path string by its syntactic domain.
type PathKind uint8

const (
	// PathOther is anything else: relative paths, file URIs, empty strings. Mappers leave them untouched.
	PathOther PathKind = iota
	// PathWindowsNative is a drive-letter path such as C:\src or C:/src.
	PathWindowsNative
	// PathWindowsUNC is \\server\share\..., including \\wsl$\<distro>\... and \\wsl.localhost\<distro>\....
	PathWindowsUNC
	// PathWindowsExtendedUNC is an extended-length path: \\?\UNC\server\share\..., \\?\C:\..., or \\.\....
	PathWindowsExtendedUNC
	// PathLinux is an absolute Linux path starting with '/'.
	PathLinux
)

// ClassifyPath reports the syntactic kind of p without touching the file system.
func ClassifyPath(p string) PathKind {
	switch {
	case strings.HasPrefix(p, `\\?\`), strings.HasPrefix(p, `\\.\`), strings.HasPrefix(p, `//?/`), strings.HasPrefix(p, `//./`):
		return PathWindowsExtendedUNC
	case strings.HasPrefix(p, `\\`), strings.HasPrefix(p, `//`) && len(p) > 2 && p[2] != '/':
		return PathWindowsUNC
	case len(p) >= 3 && isASCIILetter(p[0]) && p[1] == ':' && (p[2] == '\\' || p[2] == '/'):
		return PathWindowsNative
	case strings.HasPrefix(p, "/"):
		return PathLinux
	}
	return PathOther
}

func isASCIILetter(b byte) bool { return (b|0x20) >= 'a' && (b|0x20) <= 'z' }

// ErrForeignPath reports a path that does not belong to the mapper's host,
// e.g. a \\wsl$ path of another distro or a drive path inside a remote workspace.
var ErrForeignPath = errors.New("workspace: path does not belong to this host")

// PathMapper converts paths between the GUI process and one workspace host.
// Implementations are pure string transforms (no file system access) and
// never splice paths into shell command lines.
type PathMapper interface {
	// ToNative returns a path the GUI process can open: unchanged for local
	// hosts, \\wsl.localhost\<distro>\... for Linux paths of a WSL host.
	ToNative(path string) (string, error)
	// ToLinux returns the absolute Linux path inside the host, accepting Linux
	// paths and UNC/extended UNC forms of the same distro. Local hosts return ErrForeignPath.
	ToLinux(path string) (string, error)
	// ClipboardForm returns the text placed on the clipboard by "Copy Path".
	// For a WSL host every absolute path (Linux, UNC, extended UNC) becomes the
	// Linux absolute path. File URIs and repository-relative paths (PathOther)
	// are returned untouched. Local hosts return path unchanged.
	ClipboardForm(path string) string
}

// WatchScope selects what a file watch reports. The wire names are "repository" and "directory".
type WatchScope uint8

const (
	// WatchRepository watches a repository work tree recursively, honoring .gitignore, and flags Git metadata changes.
	WatchRepository WatchScope = iota + 1
	// WatchDirectory watches the direct children of one directory.
	WatchDirectory
)

// String returns the wire name of s.
func (s WatchScope) String() string {
	switch s {
	case WatchRepository:
		return "repository"
	case WatchDirectory:
		return "directory"
	}
	return fmt.Sprintf("WatchScope(%d)", uint8(s))
}

// FileChanges is a coalesced invalidation batch.
type FileChanges struct {
	// Paths are relative to the watched root, slash-separated. Full supersedes them.
	Paths []string `json:"paths,omitempty"`
	// Full requests a bounded rescan (overflow, watcher restart).
	Full bool `json:"full,omitempty"`
	// GitChanged reports a change under the repository's Git metadata.
	GitChanged bool `json:"git_changed,omitempty"`
}

// Subscription is one reference to a shared watch. Watches are shared per
// (host, root, scope); the last Close stops the underlying watcher.
type Subscription interface {
	// Events delivers a coalesced wakeup whenever changes are pending; it is closed after Close or a fatal error.
	Events() <-chan struct{}
	// TakeChanges returns and clears the pending batch.
	TakeChanges() FileChanges
	// Err reports the error that closed Events, or nil.
	Err() error
	// Close releases this reference. It is idempotent.
	Close() error
}

// FileWatcher subscribes to OS change events. On WSL hosts watching runs
// inside the distro (never by recursively scanning \\wsl$).
type FileWatcher interface {
	Watch(ctx context.Context, root string, scope WatchScope) (Subscription, error)
}

// Review read limits shared by the local reader and the WSL runner.
const (
	MaxReviewBytes        = 4_375_000
	ReviewReadConcurrency = 3
	ReviewReadTimeout     = 30 * time.Second
)

// ReviewRequest asks for the current file and an optional comparison base.
type ReviewRequest struct {
	// Root is the absolute repository root in the host's path domain.
	Root string
	// Path is repository-relative (only normal components); empty means the file
	// no longer exists and Current is empty.
	Path string
	// Base is a Git object spec "<rev>:<path>" (never starting with '-'); empty means no base.
	Base string
}

// ReviewContents is UTF-8 text; binary files (NUL bytes) and files over MaxReviewBytes are rejected.
type ReviewContents struct {
	HasBase bool
	Base    string
	Current string
}

// ErrReviewTooLarge and ErrReviewBinary report bounded-read rejections.
var (
	ErrReviewTooLarge = errors.New("workspace: file is too large to display")
	ErrReviewBinary   = errors.New("workspace: binary file")
)

// ReviewReader performs bounded reads for the review and preview panes.
// Cancelling ctx cancels the in-flight read on the host.
type ReviewReader interface {
	Read(ctx context.Context, req ReviewRequest) (ReviewContents, error)
}

// StatusEntry is one porcelain v1 entry. Index and Worktree are the X/Y status bytes.
type StatusEntry struct {
	Path     string
	OrigPath string
	Index    byte
	Worktree byte
}

// RepoStatus is the repository state shown by the Git status bar and review panel.
type RepoStatus struct {
	Branch   string
	Upstream string
	Ahead    int
	Behind   int
	Entries  []StatusEntry
}

// FileDiff is the Git working tree truth for one file. It is never merged with ToolChange records.
type FileDiff struct {
	Path      string
	OrigPath  string
	Patch     string
	Additions int
	Deletions int
	Binary    bool
	Truncated bool
}

// GitService runs Git inside the workspace host (inside the distro for WSL).
// All outputs are bounded by MaxReviewBytes; cancelling ctx kills the Git process.
type GitService interface {
	Status(ctx context.Context, root string) (RepoStatus, error)
	// DiffWorktree diffs HEAD against the working tree (staged and unstaged, plus untracked files).
	DiffWorktree(ctx context.Context, root string) ([]FileDiff, error)
	// DiffMergeBase diffs merge-base(HEAD, base) against the working tree.
	DiffMergeBase(ctx context.Context, root, base string) ([]FileDiff, error)
	// ShowBlob returns the content of a "<rev>:<path>" object spec.
	ShowBlob(ctx context.Context, root, spec string) ([]byte, error)
}

// LSPConn is a JSON-RPC connection to one language server.
type LSPConn interface {
	Call(ctx context.Context, method string, params, result any) error
	Notify(ctx context.Context, method string, params any) error
}

// LSPManager starts language servers lazily per (language, workspace). Each
// Acquire returns a release func; servers are reference counted and the last
// release stops the server. Release is idempotent. No server starts merely
// because a language is detected.
type LSPManager interface {
	Acquire(ctx context.Context, lang string, ws Workspace) (conn LSPConn, release func(), err error)
}
