package git

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/workspace"
)

// Options configures a workspace Git Service.
type Options struct {
	Host      workspace.Host
	Runner    RunnerExecutor
	GitBinary string
	Limits    SizeLimits
}

// Service implements workspace.GitService for local repositories (argv exec)
// and WSL / remote repositories (delegated via RunnerExecutor).
type Service struct {
	host   workspace.Host
	runner RunnerExecutor
	gitBin string
	limits SizeLimits
}

var _ workspace.GitService = (*Service)(nil)

// NewLocalService constructs a GitService targeting the local machine.
func NewLocalService() *Service {
	s, _ := NewService(Options{
		Host: workspace.Host{Kind: workspace.HostLocal, ID: "local"},
	})
	return s
}

// NewService validates host and runner configuration and returns a Service.
func NewService(opts Options) (*Service, error) {
	host := opts.Host
	if host.Kind == "" && host.ID == "" {
		host = workspace.Host{Kind: workspace.HostLocal, ID: "local"}
	}
	if err := host.Validate(); err != nil {
		return nil, err
	}
	if host.Kind != workspace.HostLocal && opts.Runner == nil {
		return nil, fmt.Errorf("%w: host %s (%s)", ErrRunnerRequired, host.Kind, host.ID)
	}
	bin := opts.GitBinary
	if bin == "" {
		bin = "git"
	}
	return &Service{
		host:   host,
		runner: opts.Runner,
		gitBin: bin,
		limits: opts.Limits.Normalize(),
	}, nil
}

// Host returns the workspace host bound to this service.
func (s *Service) Host() workspace.Host { return s.host }

// Limits returns the normalized diff size limits used by this service.
func (s *Service) Limits() SizeLimits { return s.limits }

// EvaluateCollapse classifies a FileDiff against the service's size limits.
func (s *Service) EvaluateCollapse(diff workspace.FileDiff) CollapseDecision {
	return EvaluateDiffSize(diff, s.limits)
}

// Status returns branch metadata and porcelain v1 status entries for root.
func (s *Service) Status(ctx context.Context, root string) (workspace.RepoStatus, error) {
	if err := ValidateRoot(s.host, root); err != nil {
		return workspace.RepoStatus{}, err
	}
	res, err := s.runGit(ctx, root, s.limits.MaxDiffBytes,
		"status", "--porcelain=v1", "-b", "-z", "--untracked-files=all",
	)
	if err != nil {
		return workspace.RepoStatus{}, err
	}
	if res.Truncated {
		return workspace.RepoStatus{}, fmt.Errorf("%w: git status output exceeded limit", workspace.ErrReviewTooLarge)
	}
	if res.ExitCode != 0 {
		return workspace.RepoStatus{}, gitExitError("status", res)
	}
	st := ParseStatusPorcelainV1Z(res.Stdout)
	if st.Branch == "HEAD" {
		if sha, err := s.shortHead(ctx, root); err == nil && sha != "" {
			st.Branch = sha
		}
	}
	return st, nil
}

// DiffWorktree diffs HEAD against the working tree (staged + unstaged) and
// appends bounded previews for untracked files.
func (s *Service) DiffWorktree(ctx context.Context, root string) ([]workspace.FileDiff, error) {
	if err := ValidateRoot(s.host, root); err != nil {
		return nil, err
	}
	hasHead, err := s.hasHeadCommit(ctx, root)
	if err != nil {
		return nil, err
	}
	if !hasHead {
		return s.diffAgainst(ctx, root, "", true)
	}
	return s.diffAgainst(ctx, root, "HEAD", false)
}

// MergeBase computes the merge-base commit SHA between HEAD and baseRef.
func (s *Service) MergeBase(ctx context.Context, root, baseRef string) (string, error) {
	if err := ValidateRoot(s.host, root); err != nil {
		return "", err
	}
	if err := ValidateRef(baseRef); err != nil {
		return "", err
	}
	res, err := s.runGit(ctx, root, 4096, "merge-base", "HEAD", baseRef)
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", gitExitError("merge-base", res)
	}
	mb := strings.TrimSpace(string(res.Stdout))
	if mb == "" {
		return "", fmt.Errorf("%w: empty merge-base for %q", ErrInvalidRef, baseRef)
	}
	return mb, nil
}

// DiffMergeBase computes merge-base(HEAD, base) and diffs it against the
// working tree (including staged, unstaged, and bounded untracked files).
func (s *Service) DiffMergeBase(ctx context.Context, root, base string) ([]workspace.FileDiff, error) {
	mb, err := s.MergeBase(ctx, root, base)
	if err != nil {
		return nil, err
	}
	return s.diffAgainst(ctx, root, mb, false)
}

// ShowBlob returns the bounded raw blob contents for a "<rev>:<path>" spec.
func (s *Service) ShowBlob(ctx context.Context, root, spec string) ([]byte, error) {
	if err := ValidateRoot(s.host, root); err != nil {
		return nil, err
	}
	if err := ValidateBlobSpec(spec); err != nil {
		return nil, err
	}
	res, err := s.runGit(ctx, root, s.limits.MaxDiffBytes, "cat-file", "blob", spec)
	if err != nil {
		return nil, err
	}
	if res.Truncated {
		return nil, fmt.Errorf("%w: blob %q exceeds %d bytes", workspace.ErrReviewTooLarge, spec, s.limits.MaxDiffBytes)
	}
	if res.ExitCode != 0 {
		return nil, gitExitError("cat-file", res)
	}
	return res.Stdout, nil
}

func (s *Service) diffAgainst(
	ctx context.Context,
	root, baseRef string,
	cachedOnly bool,
) ([]workspace.FileDiff, error) {
	numstatArgs := []string{"diff", "-M", "--numstat", "-z"}
	if cachedOnly {
		numstatArgs = append(numstatArgs, "--cached")
	} else {
		numstatArgs = append(numstatArgs, baseRef)
	}
	nsRes, err := s.runGit(ctx, root, s.limits.MaxDiffBytes, numstatArgs...)
	if err != nil {
		return nil, err
	}
	if nsRes.ExitCode != 0 {
		return nil, gitExitError("diff --numstat", nsRes)
	}
	stats := ParseNumStatZ(nsRes.Stdout)

	statusRes, err := s.runGit(ctx, root, s.limits.MaxDiffBytes,
		"status", "--porcelain=v1", "-z", "--untracked-files=all",
	)
	if err != nil {
		return nil, err
	}
	if statusRes.ExitCode != 0 {
		return nil, gitExitError("status", statusRes)
	}
	status := ParseStatusPorcelainV1Z(statusRes.Stdout)

	trackedDiffs, err := s.loadTrackedDiffs(ctx, root, baseRef, cachedOnly, stats)
	if err != nil {
		return nil, err
	}

	seen := make(map[string]struct{}, len(trackedDiffs))
	for _, fd := range trackedDiffs {
		seen[fd.Path] = struct{}{}
	}

	for _, entry := range status.Entries {
		if entry.Index != '?' || entry.Worktree != '?' {
			continue
		}
		if _, dup := seen[entry.Path]; dup {
			continue
		}
		if err := ValidateRelativePath(entry.Path); err != nil {
			continue
		}
		ufd, ok, err := s.loadUntrackedFileDiff(ctx, root, entry.Path)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			continue
		}
		if ok {
			trackedDiffs = append(trackedDiffs, ufd)
		}
	}

	return trackedDiffs, nil
}

func (s *Service) loadTrackedDiffs(
	ctx context.Context,
	root, baseRef string,
	cachedOnly bool,
	stats []numStatRecord,
) ([]workspace.FileDiff, error) {
	if len(stats) == 0 {
		return nil, nil
	}

	var prefiltered []workspace.FileDiff
	var excludes []string
	var renderCandidates []numStatRecord

	for _, rec := range stats {
		switch {
		case rec.Binary:
			prefiltered = append(prefiltered, workspace.FileDiff{
				Path:     rec.Path,
				OrigPath: rec.OrigPath,
				Binary:   true,
			})
			excludes = append(excludes, rec.Path)
			if rec.OrigPath != "" {
				excludes = append(excludes, rec.OrigPath)
			}
		case rec.Deletions > s.limits.DeletionLineRenderLimit:
			prefiltered = append(prefiltered, workspace.FileDiff{
				Path:      rec.Path,
				OrigPath:  rec.OrigPath,
				Additions: rec.Additions,
				Deletions: rec.Deletions,
				Truncated: true,
			})
			excludes = append(excludes, rec.Path)
			if rec.OrigPath != "" {
				excludes = append(excludes, rec.OrigPath)
			}
		default:
			renderCandidates = append(renderCandidates, rec)
		}
	}

	var parsed []workspace.FileDiff
	if len(renderCandidates) > 0 {
		ctxFlag := fmt.Sprintf("--unified=%d", s.limits.ContextLines)
		diffArgs := []string{"diff", "-M", "--no-color", ctxFlag}
		if cachedOnly {
			diffArgs = append(diffArgs, "--cached")
		} else {
			diffArgs = append(diffArgs, baseRef)
		}
		if len(excludes) > 0 {
			diffArgs = append(diffArgs, "--", ".")
			for _, ex := range excludes {
				diffArgs = append(diffArgs, ":(exclude,literal)"+ex)
			}
		}

		res, err := s.runGit(ctx, root, s.limits.MaxDiffBytes, diffArgs...)
		if err != nil {
			return nil, err
		}
		if res.ExitCode != 0 && !(res.ExitCode == 1 && len(res.Stdout) > 0) {
			return nil, gitExitError("diff", res)
		}

		if !res.Truncated {
			parsed = ParseUnifiedDiff(string(res.Stdout), s.limits)
		} else {
			// Combined diff exceeded MaxDiffBytes; load each candidate file
			// individually with its own bounded budget so one oversized file
			// cannot starve normal files.
			parsed, err = s.loadCandidateDiffsIndividually(ctx, root, baseRef, cachedOnly, renderCandidates)
			if err != nil {
				return nil, err
			}
		}
	}

	byPath := make(map[string]workspace.FileDiff, len(parsed)+len(prefiltered))
	for _, fd := range prefiltered {
		byPath[fd.Path] = fd
	}
	for _, fd := range parsed {
		byPath[fd.Path] = fd
	}

	ordered := make([]workspace.FileDiff, 0, len(stats))
	for _, rec := range stats {
		if fd, ok := byPath[rec.Path]; ok {
			if fd.OrigPath == "" && rec.OrigPath != "" {
				fd.OrigPath = rec.OrigPath
			}
			ordered = append(ordered, fd)
			continue
		}
		// Fallback for edge cases like pure mode change or empty diff entry.
		ordered = append(ordered, workspace.FileDiff{
			Path:      rec.Path,
			OrigPath:  rec.OrigPath,
			Additions: rec.Additions,
			Deletions: rec.Deletions,
			Binary:    rec.Binary,
		})
	}
	return ordered, nil
}

func (s *Service) loadCandidateDiffsIndividually(
	ctx context.Context,
	root, baseRef string,
	cachedOnly bool,
	candidates []numStatRecord,
) ([]workspace.FileDiff, error) {
	ctxFlag := fmt.Sprintf("--unified=%d", s.limits.ContextLines)
	out := make([]workspace.FileDiff, 0, len(candidates))
	for _, rec := range candidates {
		args := []string{"diff", "-M", "--no-color", ctxFlag}
		if cachedOnly {
			args = append(args, "--cached")
		} else {
			args = append(args, baseRef)
		}
		args = append(args, "--")
		if rec.OrigPath != "" {
			args = append(args, rec.OrigPath)
		}
		args = append(args, rec.Path)

		res, err := s.runGit(ctx, root, s.limits.MaxDiffBytes, args...)
		if err != nil {
			return nil, err
		}
		if res.Truncated {
			out = append(out, workspace.FileDiff{
				Path:      rec.Path,
				OrigPath:  rec.OrigPath,
				Additions: rec.Additions,
				Deletions: rec.Deletions,
				Truncated: true,
			})
			continue
		}
		if res.ExitCode != 0 && !(res.ExitCode == 1 && len(res.Stdout) > 0) {
			return nil, gitExitError("diff", res)
		}
		parsed := ParseUnifiedDiff(string(res.Stdout), s.limits)
		if len(parsed) > 0 {
			out = append(out, parsed[0])
		} else {
			out = append(out, workspace.FileDiff{
				Path:      rec.Path,
				OrigPath:  rec.OrigPath,
				Additions: rec.Additions,
				Deletions: rec.Deletions,
			})
		}
	}
	return out, nil
}

func (s *Service) loadUntrackedFileDiff(
	ctx context.Context,
	root, relPath string,
) (workspace.FileDiff, bool, error) {
	if s.host.Kind == workspace.HostLocal {
		absPath := filepath.Join(root, filepath.FromSlash(relPath))
		data, isDir, truncated, err := readBoundedLocalFile(absPath, s.limits.MaxDiffBytes)
		if err != nil {
			return workspace.FileDiff{}, false, err
		}
		if isDir {
			// Directory entry (e.g. nested worktree); skip cleanly.
			return workspace.FileDiff{}, false, nil
		}
		return BuildUntrackedPatch(relPath, data, truncated, s.limits), true, nil
	}

	// Non-local hosts (WSL / remote) preview untracked files strictly inside
	// the remote execution domain via RunnerExecutor (never via local OS I/O).
	ctxFlag := fmt.Sprintf("--unified=%d", s.limits.ContextLines)
	res, err := s.runGit(ctx, root, s.limits.MaxDiffBytes,
		"diff", "--no-index", "--no-color", ctxFlag, "--", "/dev/null", relPath,
	)
	if err != nil {
		return workspace.FileDiff{}, false, err
	}
	if res.Truncated {
		return workspace.FileDiff{Path: relPath, Truncated: true}, true, nil
	}
	// git diff --no-index exits 1 when differences exist, 0 for empty files.
	if res.ExitCode != 0 && res.ExitCode != 1 {
		return workspace.FileDiff{}, false, gitExitError("diff --no-index", res)
	}
	if len(res.Stdout) == 0 {
		return BuildUntrackedPatch(relPath, []byte{}, false, s.limits), true, nil
	}
	parsed := ParseUnifiedDiff(string(res.Stdout), s.limits)
	if len(parsed) == 0 {
		return BuildUntrackedPatch(relPath, []byte{}, false, s.limits), true, nil
	}
	fd := parsed[0]
	fd.Path = relPath
	fd.OrigPath = ""
	return fd, true, nil
}

func (s *Service) hasHeadCommit(ctx context.Context, root string) (bool, error) {
	res, err := s.runGit(ctx, root, 256, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return false, err
	}
	return res.ExitCode == 0, nil
}

func (s *Service) shortHead(ctx context.Context, root string) (string, error) {
	res, err := s.runGit(ctx, root, 256, "rev-parse", "--short", "HEAD")
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", gitExitError("rev-parse", res)
	}
	return strings.TrimSpace(string(res.Stdout)), nil
}

func (s *Service) runGit(
	ctx context.Context,
	root string,
	maxBytes int,
	args ...string,
) (ExecResult, error) {
	argv := make([]string, 0, len(args)+6)
	argv = append(argv,
		s.gitBin,
		"--no-optional-locks",
		"-c", "diff.autoRefreshIndex=false",
		"-c", "core.quotepath=false",
	)
	argv = append(argv, args...)

	req := ExecRequest{
		Host:     s.host,
		Root:     root,
		Argv:     argv,
		Env:      []string{"GIT_OPTIONAL_LOCKS=0"},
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

func gitExitError(op string, res ExecResult) error {
	msg := strings.TrimSpace(string(res.Stderr))
	if msg == "" {
		msg = strings.TrimSpace(string(res.Stdout))
	}
	if msg == "" {
		return fmt.Errorf("git %s failed with exit code %d", op, res.ExitCode)
	}
	return fmt.Errorf("git %s failed (exit %d): %s", op, res.ExitCode, msg)
}
