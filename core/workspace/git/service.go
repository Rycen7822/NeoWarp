package git

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/core/workspace"
)

const (
	repoRootCacheTTL        = 5 * time.Second
	repoRootCacheMaxEntries = 64
)

type repoRootCacheEntry struct {
	top      string
	cachedAt time.Time
}

type Options struct {
	Host      workspace.Host
	Runner    RunnerExecutor
	GitBinary string
	Limits    SizeLimits
}

// RepoRootResolver resolves any directory inside a repository to its top-level root.
type RepoRootResolver interface {
	ResolveRepoRoot(ctx context.Context, dir string) (string, error)
}

type WorktreeDiffStats struct {
	Files     int
	Additions int
	Deletions int
}

type DiffStatsProvider interface {
	DiffWorktreeStats(ctx context.Context, root string, status workspace.RepoStatus) (WorktreeDiffStats, error)
	DiffMergeBaseStats(ctx context.Context, root, base string, status workspace.RepoStatus) (WorktreeDiffStats, error)
}

type BranchLister interface {
	ListBranches(ctx context.Context, root string) (BranchList, error)
}

// Service implements workspace.GitService for local repositories (argv exec)
// and WSL / remote repositories (delegated via RunnerExecutor).
type Service struct {
	host        workspace.Host
	runner      RunnerExecutor
	gitBin      string
	limits      SizeLimits
	rootCacheMu sync.Mutex
	rootCache   map[string]repoRootCacheEntry
}

var (
	_ workspace.GitService = (*Service)(nil)
	_ RepoRootResolver     = (*Service)(nil)
	_ DiffStatsProvider    = (*Service)(nil)
	_ BranchLister         = (*Service)(nil)
)

func NewLocalService() *Service {
	s, _ := NewService(Options{
		Host: workspace.Host{Kind: workspace.HostLocal, ID: "local"},
	})
	return s
}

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

func (s *Service) Host() workspace.Host { return s.host }

func (s *Service) Limits() SizeLimits { return s.limits }

func (s *Service) EvaluateCollapse(diff workspace.FileDiff) CollapseDecision {
	return EvaluateDiffSize(diff, s.limits)
}

func (s *Service) repoRootCacheKey(dir string) string {
	norm := normalizeGitPath(s.host, strings.TrimSpace(dir))
	if s.host.Kind == workspace.HostLocal && runtime.GOOS == "windows" {
		return strings.ToLower(norm)
	}
	return norm
}

func (s *Service) cachedRepoRoot(dir string) (string, bool) {
	key := s.repoRootCacheKey(dir)
	if key == "" {
		return "", false
	}
	now := time.Now()
	s.rootCacheMu.Lock()
	ent, ok := s.rootCache[key]
	if ok && now.Sub(ent.cachedAt) >= repoRootCacheTTL {
		delete(s.rootCache, key)
		ok = false
	}
	s.rootCacheMu.Unlock()
	if !ok {
		return "", false
	}
	if s.host.Kind == workspace.HostLocal {
		if _, err := os.Stat(dir); err != nil {
			s.invalidateRepoRootCache(dir)
			return "", false
		}
		if _, err := os.Stat(filepath.Join(ent.top, ".git")); err != nil {
			s.invalidateRepoRootCache(dir)
			return "", false
		}
	}
	return ent.top, true
}

func (s *Service) storeRepoRoot(dir, top string) {
	key := s.repoRootCacheKey(dir)
	if key == "" || top == "" {
		return
	}
	now := time.Now()
	s.rootCacheMu.Lock()
	if s.rootCache == nil {
		s.rootCache = make(map[string]repoRootCacheEntry)
	}
	if len(s.rootCache) >= repoRootCacheMaxEntries {
		for k, v := range s.rootCache {
			if now.Sub(v.cachedAt) >= repoRootCacheTTL {
				delete(s.rootCache, k)
			}
		}
		if len(s.rootCache) >= repoRootCacheMaxEntries {
			clear(s.rootCache)
		}
	}
	s.rootCache[key] = repoRootCacheEntry{top: top, cachedAt: now}
	s.rootCacheMu.Unlock()
}

func (s *Service) invalidateRepoRootCache(dir string) {
	s.rootCacheMu.Lock()
	defer s.rootCacheMu.Unlock()
	if len(s.rootCache) == 0 {
		return
	}
	if strings.TrimSpace(dir) == "" {
		clear(s.rootCache)
		return
	}
	key := s.repoRootCacheKey(dir)
	delete(s.rootCache, key)
	for k, v := range s.rootCache {
		if s.repoRootCacheKey(v.top) == key {
			delete(s.rootCache, k)
		}
	}
}

// ResolveRepoRoot resolves dir to the canonical repository worktree top-level.
func (s *Service) ResolveRepoRoot(ctx context.Context, dir string) (string, error) {
	if err := ValidateRoot(s.host, dir); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if top, ok := s.cachedRepoRoot(dir); ok {
		return top, nil
	}
	res, err := s.runGit(ctx, dir, 8192, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", gitExitError("rev-parse", res)
	}
	top := normalizeGitPath(s.host, strings.TrimSpace(string(res.Stdout)))
	if top == "" {
		return "", fmt.Errorf("%w: empty repository top-level for %q", ErrInvalidRoot, dir)
	}
	if err := ValidateRoot(s.host, top); err != nil {
		return "", err
	}
	s.storeRepoRoot(dir, top)
	return top, nil
}

// Status returns branch metadata and porcelain v1 status entries for root.
func (s *Service) Status(ctx context.Context, root string) (workspace.RepoStatus, error) {
	repoRoot, err := s.ResolveRepoRoot(ctx, root)
	if err != nil {
		return workspace.RepoStatus{}, err
	}
	res, err := s.runGit(ctx, repoRoot, s.limits.MaxDiffBytes,
		"status", "--porcelain=v1", "-b", "-z", "--untracked-files=all",
	)
	if err != nil {
		return workspace.RepoStatus{}, err
	}
	if res.Truncated {
		return workspace.RepoStatus{}, fmt.Errorf("%w: git status output exceeded limit", workspace.ErrReviewTooLarge)
	}
	if res.ExitCode != 0 {
		s.invalidateRepoRootCache(root)
		return workspace.RepoStatus{}, gitExitError("status", res)
	}
	st := ParseStatusPorcelainV1Z(res.Stdout)
	if st.Branch == "HEAD" {
		if sha, err := s.shortHead(ctx, repoRoot); err == nil && sha != "" {
			st.Branch = sha
		}
	}
	return st, nil
}

// DiffWorktree diffs HEAD against the working tree (staged + unstaged) and
// appends bounded previews for untracked files.
func (s *Service) DiffWorktree(ctx context.Context, root string) ([]workspace.FileDiff, error) {
	repoRoot, err := s.ResolveRepoRoot(ctx, root)
	if err != nil {
		return nil, err
	}
	diffs, err := s.diffAgainst(ctx, repoRoot, "HEAD", false)
	if err == nil {
		return diffs, nil
	}
	if ctx.Err() != nil {
		return nil, err
	}
	hasHead, headErr := s.hasHeadCommit(ctx, repoRoot)
	if headErr != nil {
		return nil, headErr
	}
	if !hasHead {
		return s.diffAgainst(ctx, repoRoot, "", true)
	}
	return nil, err
}

// MergeBase computes the merge-base commit SHA between HEAD and baseRef.
func (s *Service) MergeBase(ctx context.Context, root, baseRef string) (string, error) {
	if err := ValidateRoot(s.host, root); err != nil {
		return "", err
	}
	if err := ValidateRef(baseRef); err != nil {
		return "", err
	}
	repoRoot, err := s.ResolveRepoRoot(ctx, root)
	if err != nil {
		return "", err
	}
	return s.mergeBaseResolved(ctx, repoRoot, baseRef)
}

func (s *Service) mergeBaseResolved(ctx context.Context, repoRoot, baseRef string) (string, error) {
	res, err := s.runGit(ctx, repoRoot, 4096, "merge-base", "HEAD", baseRef)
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
	if err := ValidateRoot(s.host, root); err != nil {
		return nil, err
	}
	if err := ValidateRef(base); err != nil {
		return nil, err
	}
	repoRoot, err := s.ResolveRepoRoot(ctx, root)
	if err != nil {
		return nil, err
	}
	mb, err := s.mergeBaseResolved(ctx, repoRoot, base)
	if err != nil {
		return nil, err
	}
	return s.diffAgainst(ctx, repoRoot, mb, false)
}

func (s *Service) DiffWorktreeStats(
	ctx context.Context,
	root string,
	status workspace.RepoStatus,
) (WorktreeDiffStats, error) {
	repoRoot, err := s.ResolveRepoRoot(ctx, root)
	if err != nil {
		return WorktreeDiffStats{}, err
	}
	stats, err := s.diffStatsAgainst(ctx, repoRoot, "HEAD", false, status)
	if err == nil {
		return stats, nil
	}
	if ctx.Err() != nil {
		return WorktreeDiffStats{}, err
	}
	hasHead, headErr := s.hasHeadCommit(ctx, repoRoot)
	if headErr != nil {
		return WorktreeDiffStats{}, headErr
	}
	if !hasHead {
		return s.diffStatsAgainst(ctx, repoRoot, "", true, status)
	}
	return WorktreeDiffStats{}, err
}

func (s *Service) DiffMergeBaseStats(
	ctx context.Context,
	root, base string,
	status workspace.RepoStatus,
) (WorktreeDiffStats, error) {
	if err := ValidateRoot(s.host, root); err != nil {
		return WorktreeDiffStats{}, err
	}
	if err := ValidateRef(base); err != nil {
		return WorktreeDiffStats{}, err
	}
	repoRoot, err := s.ResolveRepoRoot(ctx, root)
	if err != nil {
		return WorktreeDiffStats{}, err
	}
	mb, err := s.mergeBaseResolved(ctx, repoRoot, base)
	if err != nil {
		return WorktreeDiffStats{}, err
	}
	return s.diffStatsAgainst(ctx, repoRoot, mb, false, status)
}

func (s *Service) diffStatsAgainst(
	ctx context.Context,
	root, baseRef string,
	cachedOnly bool,
	status workspace.RepoStatus,
) (WorktreeDiffStats, error) {
	nsRes, err := s.runGit(ctx, root, s.limits.MaxDiffBytes,
		"diff", "-M", "--numstat", "-z", diffRefArg(baseRef, cachedOnly),
	)
	if err != nil {
		return WorktreeDiffStats{}, err
	}
	if nsRes.ExitCode != 0 {
		return WorktreeDiffStats{}, gitExitError("diff --numstat", nsRes)
	}
	records := ParseNumStatZ(nsRes.Stdout)
	var out WorktreeDiffStats
	seen := make(map[string]struct{}, len(records))
	for _, rec := range records {
		seen[rec.Path] = struct{}{}
		out.Files++
		out.Additions += rec.Additions
		out.Deletions += rec.Deletions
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
		adds, ok, err := s.countUntrackedFileAdditions(ctx, root, entry.Path)
		if err != nil {
			if ctx.Err() != nil {
				return WorktreeDiffStats{}, ctx.Err()
			}
			continue
		}
		if ok {
			seen[entry.Path] = struct{}{}
			out.Files++
			out.Additions += adds
		}
	}
	return out, nil
}

func (s *Service) countUntrackedFileAdditions(
	ctx context.Context,
	root, relPath string,
) (int, bool, error) {
	if s.host.Kind == workspace.HostLocal {
		absPath := filepath.Join(root, filepath.FromSlash(relPath))
		data, isDir, truncated, err := readBoundedLocalFile(absPath, s.limits.MaxDiffBytes)
		if err != nil {
			return 0, false, err
		}
		if isDir {
			return 0, false, nil
		}
		return countUntrackedLines(data, truncated, s.limits), true, nil
	}
	res, err := s.runGit(ctx, root, 4096,
		"diff", "--no-index", "--numstat", "-z", "--", "/dev/null", relPath,
	)
	if err != nil {
		return 0, false, err
	}
	if res.ExitCode != 0 && res.ExitCode != 1 {
		return 0, false, gitExitError("diff --no-index", res)
	}
	parsed := ParseNumStatZ(res.Stdout)
	if len(parsed) == 0 {
		return 0, true, nil
	}
	return parsed[0].Additions, true, nil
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
	var (
		nsRes     ExecResult
		nsErr     error
		statusRes ExecResult
		statusErr error
		wg        sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		nsRes, nsErr = s.runGit(ctx, root, s.limits.MaxDiffBytes,
			"diff", "-M", "--numstat", "-z", diffRefArg(baseRef, cachedOnly),
		)
	}()
	go func() {
		defer wg.Done()
		statusRes, statusErr = s.runGit(ctx, root, s.limits.MaxDiffBytes,
			"status", "--porcelain=v1", "-z", "--untracked-files=all",
		)
	}()
	wg.Wait()

	if nsErr != nil {
		return nil, nsErr
	}
	if nsRes.ExitCode != 0 {
		return nil, gitExitError("diff --numstat", nsRes)
	}
	if statusErr != nil {
		return nil, statusErr
	}
	if statusRes.ExitCode != 0 {
		return nil, gitExitError("status", statusRes)
	}
	stats := ParseNumStatZ(nsRes.Stdout)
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
		diffArgs := []string{"diff", "-M", "--no-color", ctxFlag, diffRefArg(baseRef, cachedOnly)}
		if len(excludes) > 0 {
			diffArgs = append(diffArgs, "--", ":(top)")
			for _, ex := range excludes {
				diffArgs = append(diffArgs, ":(top,exclude,literal)"+ex)
			}
		}

		res, err := s.runGit(ctx, root, s.limits.MaxDiffBytes, diffArgs...)
		if err != nil {
			return nil, err
		}
		if isDiffExitErr(res) {
			return nil, gitExitError("diff", res)
		}

		if !res.Truncated {
			parsed = ParseUnifiedDiff(string(res.Stdout), s.limits)
		} else {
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
		args := []string{"diff", "-M", "--no-color", ctxFlag, diffRefArg(baseRef, cachedOnly), "--"}
		if rec.OrigPath != "" {
			args = append(args, ":(top,literal)"+rec.OrigPath)
		}
		args = append(args, ":(top,literal)"+rec.Path)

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
		if isDiffExitErr(res) {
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
			return workspace.FileDiff{}, false, nil
		}
		return BuildUntrackedPatch(relPath, data, truncated, s.limits), true, nil
	}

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
	if res.ExitCode != 0 && res.ExitCode != 1 {
		return workspace.FileDiff{}, false, gitExitError("diff --no-index", res)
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
	argv := make([]string, 0, len(args)+8)
	argv = append(argv,
		s.gitBin,
		"--no-optional-locks",
		"-c", "diff.autoRefreshIndex=false",
		"-c", "diff.relative=false",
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

func diffRefArg(baseRef string, cachedOnly bool) string {
	if cachedOnly {
		return "--cached"
	}
	return baseRef
}

func isDiffExitErr(res ExecResult) bool {
	return res.ExitCode != 0 && !(res.ExitCode == 1 && len(res.Stdout) > 0)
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
