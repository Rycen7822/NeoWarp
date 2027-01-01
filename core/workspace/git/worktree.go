package git

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Rycen7822/NeoWarp/core/workspace"
)

// RepoInspection reports whether a directory is inside a Git repository along
// with its canonical worktree root and active branch or short commit SHA.
type RepoInspection struct {
	IsGit  bool   `json:"is_git"`
	Root   string `json:"root,omitempty"`
	Branch string `json:"branch,omitempty"`
}

type WorktreeInfo struct {
	Path     string `json:"path"`
	Head     string `json:"head,omitempty"`
	Branch   string `json:"branch,omitempty"`
	IsMain   bool   `json:"is_main"`
	Bare     bool   `json:"bare,omitempty"`
	Detached bool   `json:"detached,omitempty"`
	Prunable bool   `json:"prunable,omitempty"`
}

type BranchList struct {
	Current       string   `json:"current,omitempty"`
	DefaultBranch string   `json:"default_branch,omitempty"`
	Branches      []string `json:"branches"`
}

type AddWorktreeOptions struct {
	Path         string
	Branch       string
	BaseRef      string
	CreateBranch bool
}

func (s *Service) InspectRepo(ctx context.Context, dir string) (RepoInspection, error) {
	if err := validateSafeRoot(s.host, dir); err != nil {
		return RepoInspection{}, err
	}
	res, err := s.runGitC(ctx, dir, 8192, "rev-parse", "--show-toplevel", "--abbrev-ref", "HEAD")
	if err != nil {
		return RepoInspection{}, err
	}
	if res.ExitCode == 0 {
		lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(string(res.Stdout), "\r\n", "\n")), "\n")
		if len(lines) >= 2 {
			root := normalizeGitPath(s.host, strings.TrimSpace(lines[0]))
			if root != "" {
				branch := strings.TrimSpace(lines[1])
				if branch == "" || branch == "HEAD" {
					branch = s.currentBranchOrHead(ctx, root)
				}
				return RepoInspection{IsGit: true, Root: root, Branch: branch}, nil
			}
		}
	}
	if isNotGitRepoStderr(res.Stderr) {
		return RepoInspection{IsGit: false}, nil
	}
	res, err = s.runGitC(ctx, dir, 8192, "rev-parse", "--show-toplevel")
	if err != nil {
		return RepoInspection{}, err
	}
	if res.ExitCode != 0 {
		if isNotGitRepoStderr(res.Stderr) {
			return RepoInspection{IsGit: false}, nil
		}
		return RepoInspection{}, gitExitError("rev-parse", res)
	}
	root := normalizeGitPath(s.host, strings.TrimSpace(string(res.Stdout)))
	if root == "" {
		return RepoInspection{IsGit: false}, nil
	}
	branch := s.currentBranchOrHead(ctx, root)
	return RepoInspection{
		IsGit:  true,
		Root:   root,
		Branch: branch,
	}, nil
}

// ListBranches returns local branches sorted by most recent commit alongside
// the current branch and detected default base branch.
func (s *Service) ListBranches(ctx context.Context, root string) (BranchList, error) {
	if err := validateSafeRoot(s.host, root); err != nil {
		return BranchList{}, err
	}
	res, err := s.runGitC(
		ctx, root, 512<<10,
		"for-each-ref", "--sort=-committerdate", "--format=%(HEAD)%09%(refname:short)", "refs/heads",
	)
	if err != nil {
		return BranchList{}, err
	}
	if res.ExitCode != 0 {
		return BranchList{}, gitExitError("for-each-ref", res)
	}
	out := parseBranchRefList(string(res.Stdout))
	if out.Current == "" {
		out.Current = s.currentBranchOrHead(ctx, root)
	}
	out.DefaultBranch = s.detectDefaultBranch(ctx, root, out.Current, out.Branches)
	return out, nil
}

func (s *Service) ListWorktrees(ctx context.Context, root string) ([]WorktreeInfo, error) {
	if err := validateSafeRoot(s.host, root); err != nil {
		return nil, err
	}
	res, err := s.runGitC(ctx, root, s.limits.MaxDiffBytes, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	if res.Truncated {
		return nil, fmt.Errorf("%w: git worktree list exceeded limit", workspace.ErrReviewTooLarge)
	}
	if res.ExitCode != 0 {
		return nil, gitExitError("worktree list", res)
	}
	list := ParseWorktreesPorcelain(res.Stdout)
	for i := range list {
		list[i].Path = normalizeGitPath(s.host, list[i].Path)
	}
	return list, nil
}

func (s *Service) AddWorktree(
	ctx context.Context,
	root string,
	opts AddWorktreeOptions,
) (WorktreeInfo, error) {
	if err := validateSafeRoot(s.host, root); err != nil {
		return WorktreeInfo{}, err
	}
	if err := validateSafeRoot(s.host, opts.Path); err != nil {
		return WorktreeInfo{}, err
	}
	if opts.Branch != "" {
		if err := ValidateRef(opts.Branch); err != nil {
			return WorktreeInfo{}, err
		}
	}
	if opts.BaseRef != "" {
		if err := ValidateRef(opts.BaseRef); err != nil {
			return WorktreeInfo{}, err
		}
	}

	args := []string{"worktree", "add"}
	detached := false
	switch {
	case opts.CreateBranch:
		if opts.Branch == "" {
			return WorktreeInfo{}, fmt.Errorf("%w: branch name required for new worktree", ErrInvalidRef)
		}
		args = append(args, "-b", opts.Branch, opts.Path)
		if opts.BaseRef != "" {
			args = append(args, opts.BaseRef)
		}
	case opts.Branch != "":
		args = append(args, opts.Path, opts.Branch)
	default:
		detached = true
		args = append(args, "--detach", opts.Path)
		if opts.BaseRef != "" {
			args = append(args, opts.BaseRef)
		}
	}

	res, err := s.runGitC(ctx, root, 64<<10, args...)
	if err != nil {
		return WorktreeInfo{}, err
	}
	if res.ExitCode != 0 {
		return WorktreeInfo{}, gitExitError("worktree add", res)
	}
	return WorktreeInfo{
		Path:     normalizeGitPath(s.host, opts.Path),
		Branch:   opts.Branch,
		Detached: detached,
	}, nil
}

func (s *Service) RemoveWorktree(
	ctx context.Context,
	root, worktreePath string,
	force bool,
) error {
	if err := validateSafeRoot(s.host, root); err != nil {
		return err
	}
	if err := validateSafeRoot(s.host, worktreePath); err != nil {
		return err
	}
	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, worktreePath)
	res, err := s.runGitC(ctx, root, 64<<10, args...)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return gitExitError("worktree remove", res)
	}
	s.invalidateRepoRootCache(worktreePath)
	return nil
}

func (s *Service) DeleteBranch(ctx context.Context, root, branch string, force bool) error {
	if err := validateSafeRoot(s.host, root); err != nil {
		return err
	}
	if err := ValidateRef(branch); err != nil {
		return err
	}
	flag := "-d"
	if force {
		flag = "-D"
	}
	res, err := s.runGitC(ctx, root, 64<<10, "branch", flag, "--", strings.TrimSpace(branch))
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return gitExitError("branch delete", res)
	}
	return nil
}

func (s *Service) Clone(ctx context.Context, parentDir, repoURL, targetPath string) (string, error) {
	if err := validateSafeRoot(s.host, parentDir); err != nil {
		return "", err
	}
	if err := validateSafeRoot(s.host, targetPath); err != nil {
		return "", err
	}
	if err := validateCloneURL(repoURL); err != nil {
		return "", err
	}
	res, err := s.runGitC(ctx, parentDir, 256<<10, "clone", "--", strings.TrimSpace(repoURL), targetPath)
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", gitExitError("clone", res)
	}
	return normalizeGitPath(s.host, targetPath), nil
}

func (s *Service) Init(ctx context.Context, dir, defaultBranch string) error {
	if err := validateSafeRoot(s.host, dir); err != nil {
		return err
	}
	args := []string{"init"}
	if strings.TrimSpace(defaultBranch) != "" {
		if err := ValidateRef(defaultBranch); err != nil {
			return err
		}
		args = append(args, "-b", defaultBranch)
	}
	res, err := s.runGitC(ctx, dir, 64<<10, args...)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return gitExitError("init", res)
	}
	s.invalidateRepoRootCache(dir)
	return nil
}

func ParseWorktreesPorcelain(raw []byte) []WorktreeInfo {
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	var out []WorktreeInfo
	var cur *WorktreeInfo
	flush := func() {
		if cur != nil && cur.Path != "" {
			if len(out) == 0 && !cur.Bare {
				cur.IsMain = true
			}
			out = append(out, *cur)
		}
		cur = nil
	}
	for _, line := range lines {
		if line == "" {
			flush()
			continue
		}
		if strings.HasPrefix(line, "worktree ") {
			flush()
			cur = &WorktreeInfo{Path: strings.TrimPrefix(line, "worktree ")}
			continue
		}
		if cur == nil {
			continue
		}
		switch {
		case strings.HasPrefix(line, "HEAD "):
			cur.Head = strings.TrimSpace(strings.TrimPrefix(line, "HEAD "))
		case strings.HasPrefix(line, "branch "):
			ref := strings.TrimSpace(strings.TrimPrefix(line, "branch "))
			cur.Branch = strings.TrimPrefix(ref, "refs/heads/")
		case line == "bare":
			cur.Bare = true
		case line == "detached":
			cur.Detached = true
		case line == "prunable" || strings.HasPrefix(line, "prunable "):
			cur.Prunable = true
		}
	}
	flush()
	return out
}

func (s *Service) runGitC(
	ctx context.Context,
	root string,
	maxBytes int,
	args ...string,
) (ExecResult, error) {
	argv := make([]string, 0, len(args)+4)
	argv = append(argv, s.gitBin, "--no-optional-locks", "-c", "core.quotepath=false")
	argv = append(argv, args...)

	req := ExecRequest{
		Host:     s.host,
		Root:     root,
		Argv:     argv,
		Env:      []string{"GIT_OPTIONAL_LOCKS=0", "LC_ALL=C"},
		MaxBytes: maxBytes,
	}
	if s.host.Kind == workspace.HostLocal {
		return execLocal(ctx, req)
	}
	if s.runner == nil {
		return ExecResult{}, ErrRunnerRequired
	}
	return s.runner.Exec(ctx, req)
}

func (s *Service) currentBranchOrHead(ctx context.Context, root string) string {
	res, err := s.runGitC(ctx, root, 256, "symbolic-ref", "--short", "HEAD")
	if err == nil && res.ExitCode == 0 {
		if b := strings.TrimSpace(string(res.Stdout)); b != "" {
			return b
		}
	}
	if sha, err := s.shortHead(ctx, root); err == nil {
		return sha
	}
	return ""
}

func (s *Service) detectDefaultBranch(ctx context.Context, root, current string, branches []string) string {
	res, err := s.runGitC(ctx, root, 256, "symbolic-ref", "--short", "refs/remotes/origin/HEAD")
	if err == nil && res.ExitCode == 0 {
		ref := strings.TrimSpace(string(res.Stdout))
		ref = strings.TrimPrefix(ref, "origin/")
		if ref != "" {
			return ref
		}
	}
	if slices.Contains(branches, "main") {
		return "main"
	}
	if slices.Contains(branches, "master") {
		return "master"
	}
	if current != "" {
		return current
	}
	if len(branches) > 0 {
		return branches[0]
	}
	return ""
}

func parseBranchRefList(raw string) BranchList {
	var out BranchList
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		if line == "" {
			continue
		}
		headMarker, name, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		out.Branches = append(out.Branches, name)
		if strings.TrimSpace(headMarker) == "*" {
			out.Current = name
		}
	}
	return out
}

func validateSafeRoot(host workspace.Host, root string) error {
	if err := ValidateRoot(host, root); err != nil {
		return err
	}
	if strings.HasPrefix(strings.TrimSpace(root), "-") {
		return fmt.Errorf("%w: path %q must not start with '-'", ErrInvalidRoot, root)
	}
	return nil
}

func validateCloneURL(raw string) error {
	u := strings.TrimSpace(raw)
	if u == "" {
		return fmt.Errorf("%w: empty clone url", ErrInvalidRef)
	}
	if strings.HasPrefix(u, "-") {
		return fmt.Errorf("%w: clone url must not start with '-'", ErrInvalidRef)
	}
	if strings.HasPrefix(strings.ToLower(u), "ext::") {
		return fmt.Errorf("%w: ext:: git transport is disallowed", ErrInvalidRef)
	}
	for i := 0; i < len(u); i++ {
		if u[i] == 0 || u[i] == '\r' || u[i] == '\n' {
			return fmt.Errorf("%w: control character in clone url", ErrInvalidRef)
		}
	}
	return nil
}

func isNotGitRepoStderr(stderr []byte) bool {
	return strings.Contains(strings.ToLower(string(stderr)), "not a git repository")
}

func normalizeGitPath(host workspace.Host, p string) string {
	if p == "" {
		return ""
	}
	if host.Kind == workspace.HostLocal {
		return filepath.Clean(filepath.FromSlash(p))
	}
	return path.Clean(p)
}
