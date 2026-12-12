// Package worktree manages isolated Git worktrees, controlled automation
// branches, conservative concurrency slots, and hard filesystem/Git safety
// enforcement for parallel NeoWarp agents.
package worktree

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
)

const (
	// DefaultAutomationBranchPrefix is the controlled prefix enforced on
	// automated agent worktree branches (e.g. neowarp/auto/<goal>/<task>).
	DefaultAutomationBranchPrefix = "neowarp/auto/"
	// DefaultMaxAgentSlots is the conservative default concurrent agent limit.
	DefaultMaxAgentSlots = 2
	// DefaultMaxHeavyTestSlots is the conservative default heavy test limit.
	DefaultMaxHeavyTestSlots = 1
)

// Worktree governance sentinel errors.
var (
	ErrInvalidConfig          = errors.New("worktree: invalid manager config")
	ErrInvalidWorktreeRequest = errors.New("worktree: invalid worktree request")
	ErrSlotLimitReached       = errors.New("worktree: concurrency slot limit reached")
	ErrWorktreeNotFound       = errors.New("worktree: worktree not found")
	ErrWorktreeExists         = errors.New("worktree: worktree already exists")
	ErrSymlinkEscape          = errors.New("worktree: symlink target violates worktree guard")
)

// SlotKind identifies a bounded scheduler execution resource pool.
type SlotKind string

const (
	SlotAgent     SlotKind = "agent"
	SlotHeavyTest SlotKind = "heavy_test"
)

// SlotUsage reports current concurrency slot consumption and limits.
type SlotUsage struct {
	AgentInUse     int `json:"agent_in_use"`
	AgentLimit     int `json:"agent_limit"`
	HeavyTestInUse int `json:"heavy_test_in_use"`
	HeavyTestLimit int `json:"heavy_test_limit"`
}

// SlotLease represents one acquired concurrency slot. Calling Release frees
// the slot idempotently.
type SlotLease struct {
	kind    SlotKind
	release func()
	once    sync.Once
}

// Kind returns the slot pool kind held by this lease.
func (l *SlotLease) Kind() SlotKind {
	if l == nil {
		return ""
	}
	return l.kind
}

// Release returns the acquired slot to the pool. Safe to call multiple times.
func (l *SlotLease) Release() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		if l.release != nil {
			l.release()
		}
	})
}

// Config configures the Git worktree governance Manager.
type Config struct {
	// RepoRoot is the absolute path to the primary Git repository root.
	RepoRoot string
	// WorktreeBaseDir is the absolute directory under which isolated agent
	// worktrees are materialized. Defaults to <RepoRoot>/.work/worktrees.
	WorktreeBaseDir string
	// AutomationBranchPrefix is the mandatory branch prefix for automated
	// worktrees (defaults to "neowarp/auto/").
	AutomationBranchPrefix string
	// MaxAgentSlots caps parallel agent worktrees (defaults to 2).
	MaxAgentSlots int
	// MaxHeavyTestSlots caps parallel heavy test runs (defaults to 1).
	MaxHeavyTestSlots int
	// WaitForSlot causes Create to wait until an agent slot is available
	// instead of immediately failing with ErrSlotLimitReached.
	WaitForSlot bool
	// Guard configures the policy Git worktree safety guard.
	Guard policy.GitWorktreeGuardConfig
}

// DefaultConfig returns a hardened Config anchored at repoRoot.
func DefaultConfig(repoRoot string) Config {
	guard := policy.DefaultGitWorktreeGuardConfig()
	guard.AutomationBranchPrefix = DefaultAutomationBranchPrefix
	return Config{
		RepoRoot:               repoRoot,
		AutomationBranchPrefix: DefaultAutomationBranchPrefix,
		MaxAgentSlots:          DefaultMaxAgentSlots,
		MaxHeavyTestSlots:      DefaultMaxHeavyTestSlots,
		Guard:                  guard,
	}
}

// CreateRequest specifies a new isolated agent worktree to create.
type CreateRequest struct {
	GoalID  string
	TaskID  string
	BaseRef string
	// Branch optionally overrides the generated branch name; it must still
	// satisfy the controlled automation branch prefix and guard rules.
	Branch string
	// DirName optionally overrides the leaf directory name under WorktreeBaseDir.
	DirName string
}

// Worktree describes one active managed Git worktree.
type Worktree struct {
	ID        string    `json:"id"`
	GoalID    string    `json:"goal_id"`
	TaskID    string    `json:"task_id"`
	Branch    string    `json:"branch"`
	Path      string    `json:"path"`
	BaseRef   string    `json:"base_ref"`
	CreatedAt time.Time `json:"created_at"`
}

// GitWorktreeInfo describes one entry from `git worktree list --porcelain`.
type GitWorktreeInfo struct {
	Path   string
	Head   string
	Branch string
	Bare   bool
}

type managedEntry struct {
	info  Worktree
	lease *SlotLease
}

// Manager governs multi-worktree isolation, concurrency slots, and hard
// filesystem/Git safety enforcement for one repository.
type Manager struct {
	cfg            Config
	repoRoot       string
	baseDir        string
	commonGitDir   string
	agentSlots     chan struct{}
	heavyTestSlots chan struct{}

	mu        sync.RWMutex
	worktrees map[string]*managedEntry
}

// NewManager validates cfg, verifies the repository is a real Git repository,
// and returns a concurrency-safe worktree Manager.
func NewManager(cfg Config) (*Manager, error) {
	if strings.TrimSpace(cfg.RepoRoot) == "" {
		return nil, fmt.Errorf("%w: repo root is required", ErrInvalidConfig)
	}
	absRepo, err := filepath.Abs(cfg.RepoRoot)
	if err != nil {
		return nil, fmt.Errorf("%w: resolve repo root: %v", ErrInvalidConfig, err)
	}
	if realRepo, err := filepath.EvalSymlinks(absRepo); err == nil {
		absRepo = realRepo
	}
	cfg.RepoRoot = filepath.Clean(absRepo)

	if strings.TrimSpace(cfg.WorktreeBaseDir) == "" {
		cfg.WorktreeBaseDir = filepath.Join(cfg.RepoRoot, ".work", "worktrees")
	}
	absBase, err := filepath.Abs(cfg.WorktreeBaseDir)
	if err != nil {
		return nil, fmt.Errorf("%w: resolve base dir: %v", ErrInvalidConfig, err)
	}
	if err := os.MkdirAll(absBase, 0o755); err != nil {
		return nil, fmt.Errorf("%w: create base dir: %v", ErrInvalidConfig, err)
	}
	if realBase, err := filepath.EvalSymlinks(absBase); err == nil {
		absBase = realBase
	}
	cfg.WorktreeBaseDir = filepath.Clean(absBase)

	if strings.TrimSpace(cfg.AutomationBranchPrefix) == "" {
		cfg.AutomationBranchPrefix = DefaultAutomationBranchPrefix
	}
	if cfg.MaxAgentSlots < 0 || cfg.MaxHeavyTestSlots < 0 {
		return nil, fmt.Errorf("%w: slot limits must be >= 0", ErrInvalidConfig)
	}
	if cfg.MaxAgentSlots == 0 {
		cfg.MaxAgentSlots = DefaultMaxAgentSlots
	}
	if cfg.MaxHeavyTestSlots == 0 {
		cfg.MaxHeavyTestSlots = DefaultMaxHeavyTestSlots
	}

	if cfg.Guard.DefaultBranch == "" {
		cfg.Guard = policy.DefaultGitWorktreeGuardConfig()
	}
	cfg.Guard.AutomationBranchPrefix = cfg.AutomationBranchPrefix
	if err := cfg.Guard.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}

	commonGitDir, err := detectGitCommonDir(context.Background(), cfg.RepoRoot)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidConfig, err)
	}

	return &Manager{
		cfg:            cfg,
		repoRoot:       cfg.RepoRoot,
		baseDir:        cfg.WorktreeBaseDir,
		commonGitDir:   commonGitDir,
		agentSlots:     make(chan struct{}, cfg.MaxAgentSlots),
		heavyTestSlots: make(chan struct{}, cfg.MaxHeavyTestSlots),
		worktrees:      make(map[string]*managedEntry),
	}, nil
}

// Config returns a copy of the resolved manager configuration.
func (m *Manager) Config() Config {
	return m.cfg
}

// SlotsInUse returns current agent and heavy-test slot consumption.
func (m *Manager) SlotsInUse() SlotUsage {
	return SlotUsage{
		AgentInUse:     len(m.agentSlots),
		AgentLimit:     cap(m.agentSlots),
		HeavyTestInUse: len(m.heavyTestSlots),
		HeavyTestLimit: cap(m.heavyTestSlots),
	}
}

// TryAcquireSlot attempts to acquire a slot without blocking.
func (m *Manager) TryAcquireSlot(kind SlotKind) (*SlotLease, error) {
	ch, err := m.slotChannel(kind)
	if err != nil {
		return nil, err
	}
	select {
	case ch <- struct{}{}:
		return &SlotLease{
			kind:    kind,
			release: func() { <-ch },
		}, nil
	default:
		return nil, fmt.Errorf("%w: %s slots full (%d/%d)", ErrSlotLimitReached, kind, len(ch), cap(ch))
	}
}

// AcquireSlot acquires a slot, waiting until one frees or ctx is canceled.
func (m *Manager) AcquireSlot(ctx context.Context, kind SlotKind) (*SlotLease, error) {
	ch, err := m.slotChannel(kind)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case ch <- struct{}{}:
		return &SlotLease{
			kind:    kind,
			release: func() { <-ch },
		}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// TryAcquireHeavyTestSlot acquires one heavy-test concurrency slot without blocking.
func (m *Manager) TryAcquireHeavyTestSlot() (*SlotLease, error) {
	return m.TryAcquireSlot(SlotHeavyTest)
}

// AcquireHeavyTestSlot acquires one heavy-test concurrency slot, respecting ctx.
func (m *Manager) AcquireHeavyTestSlot(ctx context.Context) (*SlotLease, error) {
	return m.AcquireSlot(ctx, SlotHeavyTest)
}

func (m *Manager) slotChannel(kind SlotKind) (chan struct{}, error) {
	switch kind {
	case SlotAgent:
		return m.agentSlots, nil
	case SlotHeavyTest:
		return m.heavyTestSlots, nil
	default:
		return nil, fmt.Errorf("%w: unknown slot kind %q", ErrInvalidConfig, kind)
	}
}

// FormatBranchName builds a validated controlled automation branch name
// `<prefix><goal>/<task>`.
func FormatBranchName(prefix, goalID, taskID string) (string, error) {
	p := strings.TrimSpace(prefix)
	if !strings.HasSuffix(p, "/") || len(p) < 2 {
		return "", fmt.Errorf("%w: invalid automation prefix %q", policy.ErrBranchPrefixRequired, prefix)
	}
	g, err := sanitizeSegment(goalID)
	if err != nil {
		return "", fmt.Errorf("%w: goal %q: %v", ErrInvalidWorktreeRequest, goalID, err)
	}
	t, err := sanitizeSegment(taskID)
	if err != nil {
		return "", fmt.Errorf("%w: task %q: %v", ErrInvalidWorktreeRequest, taskID, err)
	}
	return p + g + "/" + t, nil
}

// Create provisions a new real Git worktree on a controlled automation branch
// and holds one agent concurrency slot until Remove or CleanupAll is called.
func (m *Manager) Create(ctx context.Context, req CreateRequest) (*Worktree, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	branch := strings.TrimSpace(req.Branch)
	if branch == "" {
		var err error
		branch, err = FormatBranchName(m.cfg.AutomationBranchPrefix, req.GoalID, req.TaskID)
		if err != nil {
			return nil, err
		}
	}
	if err := policy.ValidateGitOp(m.cfg.Guard, policy.GitOpSpec{
		Kind:         policy.GitOpCreateBranch,
		WorktreeRoot: m.repoRoot,
		TargetBranch: branch,
	}); err != nil {
		return nil, err
	}

	baseRef := strings.TrimSpace(req.BaseRef)
	if baseRef == "" {
		baseRef = "HEAD"
	}
	if strings.HasPrefix(baseRef, "-") || strings.ContainsAny(baseRef, "\x00\r\n") {
		return nil, fmt.Errorf("%w: invalid base ref %q", ErrInvalidWorktreeRequest, baseRef)
	}

	var lease *SlotLease
	var err error
	if m.cfg.WaitForSlot {
		lease, err = m.AcquireSlot(ctx, SlotAgent)
	} else {
		lease, err = m.TryAcquireSlot(SlotAgent)
	}
	if err != nil {
		return nil, err
	}

	wtID := newShortID()
	dirName := strings.TrimSpace(req.DirName)
	if dirName == "" {
		gSeg, gErr := sanitizeSegment(req.GoalID)
		tSeg, tErr := sanitizeSegment(req.TaskID)
		if gErr == nil && tErr == nil {
			dirName = fmt.Sprintf("%s-%s-%s", gSeg, tSeg, wtID)
		} else {
			dirName = "wt-" + wtID
		}
	} else {
		var sErr error
		dirName, sErr = sanitizeSegment(dirName)
		if sErr != nil {
			lease.Release()
			return nil, fmt.Errorf("%w: dir name %q: %v", ErrInvalidWorktreeRequest, req.DirName, sErr)
		}
	}

	wtPath := filepath.Join(m.baseDir, dirName)
	if err := policy.ValidateProtectedGitPath(m.baseDir, wtPath); err != nil {
		lease.Release()
		return nil, err
	}
	if _, statErr := os.Stat(wtPath); statErr == nil {
		lease.Release()
		return nil, fmt.Errorf("%w: %s", ErrWorktreeExists, wtPath)
	}

	if _, err := runGitRaw(ctx, m.repoRoot, "worktree", "add", "-b", branch, wtPath, baseRef); err != nil {
		lease.Release()
		return nil, fmt.Errorf("worktree: git worktree add failed: %w", err)
	}

	realWtPath := filepath.Clean(wtPath)
	if resolved, err := filepath.EvalSymlinks(wtPath); err == nil {
		realWtPath = filepath.Clean(resolved)
	}
	if err := policy.ValidateWorktreePath(m.baseDir, realWtPath); err != nil {
		_, _ = runGitRaw(ctx, m.repoRoot, "worktree", "remove", "--force", realWtPath)
		_ = os.RemoveAll(realWtPath)
		lease.Release()
		return nil, err
	}

	wt := Worktree{
		ID:        wtID,
		GoalID:    strings.TrimSpace(req.GoalID),
		TaskID:    strings.TrimSpace(req.TaskID),
		Branch:    branch,
		Path:      realWtPath,
		BaseRef:   baseRef,
		CreatedAt: time.Now().UTC(),
	}

	m.mu.Lock()
	m.worktrees[wt.ID] = &managedEntry{
		info:  wt,
		lease: lease,
	}
	m.mu.Unlock()

	out := wt
	return &out, nil
}

// Get returns the active managed Worktree by ID or path.
func (m *Manager) Get(idOrPath string) (*Worktree, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if ent, ok := m.worktrees[idOrPath]; ok {
		cp := ent.info
		return &cp, true
	}
	clean := filepath.Clean(idOrPath)
	for _, ent := range m.worktrees {
		if strings.EqualFold(ent.info.Path, clean) {
			cp := ent.info
			return &cp, true
		}
	}
	return nil, false
}

// List returns all currently active managed worktrees sorted by creation time.
func (m *Manager) List() []Worktree {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Worktree, 0, len(m.worktrees))
	for _, ent := range m.worktrees {
		out = append(out, ent.info)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Remove safely tears down a managed worktree, prunes stale Git worktree
// metadata, optionally deletes its controlled automation branch, and releases
// its agent concurrency slot.
func (m *Manager) Remove(ctx context.Context, idOrPath string, deleteBranch bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	ent, err := m.detachEntry(idOrPath)
	if err != nil {
		return err
	}
	defer ent.lease.Release()

	if err := policy.ValidateWorktreePath(m.baseDir, ent.info.Path); err != nil {
		return err
	}

	var removeErr error
	if _, err := runGitRaw(ctx, m.repoRoot, "worktree", "remove", "--force", ent.info.Path); err != nil {
		removeErr = err
		if rmErr := os.RemoveAll(ent.info.Path); rmErr != nil {
			removeErr = fmt.Errorf("%v; fallback remove: %w", removeErr, rmErr)
		} else {
			removeErr = nil
		}
	}
	_, _ = runGitRaw(ctx, m.repoRoot, "worktree", "prune")

	if deleteBranch && ent.info.Branch != "" {
		if err := policy.ValidateGitOp(m.cfg.Guard, policy.GitOpSpec{
			Kind:         policy.GitOpDeleteBranch,
			WorktreeRoot: m.repoRoot,
			TargetBranch: ent.info.Branch,
		}); err != nil {
			return err
		}
		if _, err := runGitRaw(ctx, m.repoRoot, "branch", "-D", ent.info.Branch); err != nil {
			if removeErr == nil {
				removeErr = fmt.Errorf("worktree: delete branch %s: %w", ent.info.Branch, err)
			}
		}
	}
	return removeErr
}

// CleanupAll safely removes all active managed worktrees and releases all slots.
func (m *Manager) CleanupAll(ctx context.Context, deleteBranches bool) error {
	active := m.List()
	var errs []error
	for _, wt := range active {
		if err := m.Remove(ctx, wt.ID, deleteBranches); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// ListGitWorktrees queries `git worktree list --porcelain` on the repository.
func (m *Manager) ListGitWorktrees(ctx context.Context) ([]GitWorktreeInfo, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	out, err := runGitRaw(ctx, m.repoRoot, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	return parseWorktreePorcelain(string(out)), nil
}

// ResolveWritePath enforces lexical worktree containment, blocks .git/hooks,
// .git/config, and .git metadata, and resolves symlinks (including dangling
// symlinks and junctions) to prevent any escape outside the worktree root.
func (m *Manager) ResolveWritePath(wt *Worktree, targetPath string) (string, error) {
	return m.resolvePath(wt, targetPath, true)
}

// ResolveReadPath enforces lexical and symlink-resolved worktree containment.
func (m *Manager) ResolveReadPath(wt *Worktree, targetPath string) (string, error) {
	return m.resolvePath(wt, targetPath, false)
}

// SafeWriteFile validates targetPath against all worktree, symlink, and
// protected .git guards before creating parent directories and writing data.
func (m *Manager) SafeWriteFile(wt *Worktree, targetPath string, data []byte, perm fs.FileMode) (string, error) {
	active, err := m.requireManaged(wt)
	if err != nil {
		return "", err
	}
	resolved, err := m.ResolveWritePath(active, targetPath)
	if err != nil {
		return "", err
	}
	parent := filepath.Dir(resolved)
	if err := policy.ValidateProtectedGitPath(active.Path, parent); err != nil {
		return "", err
	}
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", err
	}
	// Re-verify after MkdirAll to defend against symlink races.
	resolved, err = m.ResolveWritePath(active, targetPath)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(resolved, data, perm); err != nil {
		return "", err
	}
	return resolved, nil
}

// SafeReadFile validates targetPath stays within the worktree before reading.
func (m *Manager) SafeReadFile(wt *Worktree, targetPath string) ([]byte, error) {
	resolved, err := m.ResolveReadPath(wt, targetPath)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(resolved)
}

// SafeRemoveFile validates targetPath against write and .git guards before removal.
func (m *Manager) SafeRemoveFile(wt *Worktree, targetPath string) error {
	resolved, err := m.ResolveWritePath(wt, targetPath)
	if err != nil {
		return err
	}
	return os.Remove(resolved)
}

// ExecGit validates op against policy.ValidateGitOp (including symlink-resolved
// target paths, protected branches, controlled prefix, force push, and dangerous
// git -c overrides) before executing git inside the isolated worktree.
func (m *Manager) ExecGit(ctx context.Context, wt *Worktree, op policy.GitOpSpec, args ...string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	active, err := m.requireManaged(wt)
	if err != nil {
		return nil, err
	}

	op.WorktreeRoot = active.Path
	gitArgs := args
	if len(gitArgs) == 0 {
		gitArgs = op.RawArgs
	}
	// Always validate the exact argv that will be executed to prevent any mismatch
	// between validated RawArgs and spawned git arguments.
	op.RawArgs = append([]string(nil), gitArgs...)
	if err := enforceSubcommandGuard(m.cfg.Guard, active.Path, &op, gitArgs); err != nil {
		return nil, err
	}

	isWrite := op.Kind != policy.GitOpRead
	for _, tp := range op.TargetPaths {
		resolved, rErr := m.resolvePath(active, tp, isWrite)
		if rErr != nil {
			return nil, rErr
		}
		op.RealTargetPaths = append(op.RealTargetPaths, resolved)
	}
	for _, rtp := range op.RealTargetPaths {
		if isWrite {
			if err := policy.ValidateProtectedGitPath(active.Path, rtp); err != nil {
				return nil, err
			}
		} else {
			if err := policy.ValidateWorktreePath(active.Path, rtp); err != nil {
				return nil, err
			}
		}
	}

	if err := policy.ValidateGitOp(m.cfg.Guard, op); err != nil {
		return nil, err
	}

	return runGitRaw(ctx, active.Path, gitArgs...)
}

// StageAndCommit stages the validated worktree-relative paths and commits them.
func (m *Manager) StageAndCommit(ctx context.Context, wt *Worktree, message string, paths ...string) ([]byte, error) {
	if strings.TrimSpace(message) == "" {
		return nil, fmt.Errorf("%w: commit message is required", ErrInvalidWorktreeRequest)
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("%w: at least one path is required to stage", ErrInvalidWorktreeRequest)
	}

	addArgs := append([]string{"add", "--"}, paths...)
	if _, err := m.ExecGit(ctx, wt, policy.GitOpSpec{
		Kind:        policy.GitOpEditFile,
		TargetPaths: paths,
	}, addArgs...); err != nil {
		return nil, err
	}

	return m.ExecGit(ctx, wt, policy.GitOpSpec{
		Kind:        policy.GitOpCommit,
		TargetPaths: paths,
	}, "commit", "-m", message)
}

// Push executes a strictly guarded git push from wt to remote/branch.
// Force pushes, direct pushes to default/protected branches, and non-prefixed
// branches are hard-blocked before git is ever invoked.
func (m *Manager) Push(
	ctx context.Context, wt *Worktree, remote, branch string, extraArgs ...string,
) ([]byte, error) {
	if strings.TrimSpace(remote) == "" {
		remote = "origin"
	}
	args := make([]string, 0, len(extraArgs)+3)
	args = append(args, "push")
	args = append(args, extraArgs...)
	args = append(args, remote)
	if strings.TrimSpace(branch) != "" {
		args = append(args, branch)
	}
	op := policy.GitOpSpec{
		Kind:         policy.GitOpPush,
		Remote:       remote,
		TargetBranch: branch,
		RawArgs:      args,
	}
	return m.ExecGit(ctx, wt, op, args...)
}

// DeleteBranch executes a guarded git branch delete, blocking protected branches.
func (m *Manager) DeleteBranch(ctx context.Context, wt *Worktree, branch string) ([]byte, error) {
	op := policy.GitOpSpec{
		Kind:         policy.GitOpDeleteBranch,
		TargetBranch: branch,
	}
	return m.ExecGit(ctx, wt, op, "branch", "-D", branch)
}

func (m *Manager) requireManaged(wt *Worktree) (*Worktree, error) {
	if wt == nil || strings.TrimSpace(wt.Path) == "" {
		return nil, ErrWorktreeNotFound
	}
	found, ok := m.Get(wt.ID)
	if !ok {
		found, ok = m.Get(wt.Path)
	}
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrWorktreeNotFound, wt.Path)
	}
	return found, nil
}

func (m *Manager) detachEntry(idOrPath string) (*managedEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ent, ok := m.worktrees[idOrPath]; ok {
		delete(m.worktrees, idOrPath)
		return ent, nil
	}
	clean := filepath.Clean(idOrPath)
	for id, ent := range m.worktrees {
		if strings.EqualFold(ent.info.Path, clean) {
			delete(m.worktrees, id)
			return ent, nil
		}
	}
	return nil, fmt.Errorf("%w: %s", ErrWorktreeNotFound, idOrPath)
}

func (m *Manager) resolvePath(wt *Worktree, targetPath string, forWrite bool) (string, error) {
	active, err := m.requireManaged(wt)
	if err != nil {
		return "", err
	}
	if forWrite {
		if err := policy.ValidateProtectedGitPath(active.Path, targetPath); err != nil {
			return "", err
		}
	} else {
		if err := policy.ValidateWorktreePath(active.Path, targetPath); err != nil {
			return "", err
		}
	}

	realRoot := filepath.Clean(active.Path)
	if resolved, err := filepath.EvalSymlinks(realRoot); err == nil {
		realRoot = filepath.Clean(resolved)
	}

	candidate := targetPath
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(realRoot, filepath.FromSlash(candidate))
	}
	candidate = filepath.Clean(candidate)

	rel, err := filepath.Rel(realRoot, candidate)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", policy.ErrPathEscapesWorktree
	}

	// Walk every path segment under realRoot and inspect with Lstat, following
	// symlinks and Windows NTFS junctions iteratively (bounded depth) so chained
	// or dangling links targeting .git/hooks, .git/config, or outside root are caught.
	if err := m.walkAndValidateLinks(realRoot, candidate, forWrite, 0); err != nil {
		return "", err
	}

	// Also resolve the deepest existing ancestor via EvalSymlinks.
	resolvedDeep, err := evalDeepestExisting(candidate)
	if err != nil {
		return "", fmt.Errorf("%w: %v", policy.ErrPathEscapesWorktree, err)
	}
	if err := m.validateResolvedTarget(realRoot, resolvedDeep, forWrite); err != nil {
		return "", err
	}
	return resolvedDeep, nil
}

const maxLinkResolveDepth = 16

func (m *Manager) walkAndValidateLinks(realRoot, candidate string, forWrite bool, depth int) error {
	if depth > maxLinkResolveDepth {
		return fmt.Errorf("%w: symlink/junction nesting limit exceeded", ErrSymlinkEscape)
	}
	rel, err := filepath.Rel(realRoot, candidate)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return policy.ErrPathEscapesWorktree
	}
	if rel == "." {
		return nil
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	curr := realRoot
	for i, seg := range parts {
		if seg == "" || seg == "." {
			continue
		}
		curr = filepath.Join(curr, seg)
		fi, lerr := os.Lstat(curr)
		if lerr != nil {
			if errors.Is(lerr, os.ErrNotExist) {
				break
			}
			return fmt.Errorf("%w: lstat %s: %v", policy.ErrPathEscapesWorktree, curr, lerr)
		}
		if fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			linkTarget, rerr := os.Readlink(curr)
			if rerr != nil {
				return fmt.Errorf("%w: readlink: %v", ErrSymlinkEscape, rerr)
			}
			linkTarget = stripWindowsDevicePrefix(linkTarget)
			resolvedLink := linkTarget
			if !filepath.IsAbs(resolvedLink) {
				resolvedLink = filepath.Join(filepath.Dir(curr), resolvedLink)
			}
			if i+1 < len(parts) {
				tail := filepath.FromSlash(strings.Join(parts[i+1:], "/"))
				resolvedLink = filepath.Join(resolvedLink, tail)
			}
			resolvedLink = filepath.Clean(resolvedLink)
			if err := m.validateResolvedTarget(realRoot, resolvedLink, forWrite); err != nil {
				return fmt.Errorf("%w: %w", ErrSymlinkEscape, err)
			}
			return m.walkAndValidateLinks(realRoot, resolvedLink, forWrite, depth+1)
		}
	}
	return nil
}

func enforceSubcommandGuard(
	guard policy.GitWorktreeGuardConfig, worktreeRoot string, op *policy.GitOpSpec, args []string,
) error {
	sub, subIdx := firstGitSubcommand(args)
	if sub == "" {
		return nil
	}
	rest := args[subIdx+1:]
	switch sub {
	case "config":
		return policy.ErrForbiddenGitConfigPath
	case "push":
		op.Kind = policy.GitOpPush
	case "merge":
		op.Kind = policy.GitOpMerge
		for _, target := range extractMergeTargets(rest) {
			if err := policy.ValidateGitOp(guard, policy.GitOpSpec{
				Kind:         policy.GitOpMerge,
				WorktreeRoot: worktreeRoot,
				TargetBranch: target,
			}); err != nil {
				return err
			}
		}
	case "branch":
		if err := validateBranchSubcommand(guard, worktreeRoot, op, rest); err != nil {
			return err
		}
	case "checkout", "switch":
		if err := validateCheckoutSwitchSubcommand(guard, worktreeRoot, op, rest); err != nil {
			return err
		}
	case "commit", "add", "rm", "mv", "reset", "clean", "apply", "am", "cherry-pick", "rebase":
		if op.Kind == policy.GitOpRead {
			op.Kind = policy.GitOpEditFile
		}
	}
	return nil
}

func validateBranchSubcommand(
	guard policy.GitWorktreeGuardConfig, worktreeRoot string, op *policy.GitOpSpec, args []string,
) error {
	var (
		isDelete      bool
		isMoveOrCopy  bool
		isForce       bool
		isListOrQuery bool
		positionals   []string
		skipNext      bool
		afterDash     bool
	)
	for _, raw := range args {
		if skipNext {
			skipNext = false
			continue
		}
		a := strings.TrimSpace(raw)
		if a == "" {
			continue
		}
		if !afterDash {
			if a == "--" {
				afterDash = true
				continue
			}
			switch a {
			case "--delete":
				isDelete = true
				continue
			case "--force":
				isForce = true
				continue
			case "--move", "--copy":
				isMoveOrCopy = true
				continue
			case "--list", "--all", "--remotes", "--show-current":
				isListOrQuery = true
				continue
			case "--contains", "--no-contains", "--merged", "--no-merged",
				"--points-at", "--sort", "--format", "--column", "--color",
				"-u", "--set-upstream-to", "--abbrev":
				isListOrQuery = true
				skipNext = true
				continue
			}
			if strings.HasPrefix(a, "--") {
				if strings.HasPrefix(a, "--contains=") || strings.HasPrefix(a, "--no-contains=") ||
					strings.HasPrefix(a, "--merged=") || strings.HasPrefix(a, "--no-merged=") ||
					strings.HasPrefix(a, "--points-at=") || strings.HasPrefix(a, "--sort=") ||
					strings.HasPrefix(a, "--format=") || strings.HasPrefix(a, "--list") {
					isListOrQuery = true
				}
				continue
			}
			if strings.HasPrefix(a, "-") && len(a) > 1 {
				for i := 1; i < len(a); i++ {
					switch a[i] {
					case 'd', 'D':
						isDelete = true
					case 'f':
						isForce = true
					case 'm', 'c':
						isMoveOrCopy = true
					case 'M', 'C':
						isMoveOrCopy = true
						isForce = true
					case 'l', 'a', 'r', 'v':
						isListOrQuery = true
					case 'u':
						skipNext = true
					}
				}
				continue
			}
		}
		positionals = append(positionals, a)
	}

	if isForce {
		return policy.ErrForcePushBlocked
	}
	if isDelete {
		op.Kind = policy.GitOpDeleteBranch
		if len(positionals) == 0 {
			return policy.ErrInvalidBranchName
		}
		for _, br := range positionals {
			if err := policy.ValidateGitOp(guard, policy.GitOpSpec{
				Kind:         policy.GitOpDeleteBranch,
				WorktreeRoot: worktreeRoot,
				TargetBranch: br,
			}); err != nil {
				return err
			}
		}
		return nil
	}
	if isMoveOrCopy {
		op.Kind = policy.GitOpCreateBranch
		if len(positionals) == 0 {
			return policy.ErrInvalidBranchName
		}
		if len(positionals) >= 2 {
			if err := policy.ValidateGitOp(guard, policy.GitOpSpec{
				Kind:         policy.GitOpDeleteBranch,
				WorktreeRoot: worktreeRoot,
				TargetBranch: positionals[0],
			}); err != nil {
				return err
			}
		}
		dest := positionals[len(positionals)-1]
		return policy.ValidateGitOp(guard, policy.GitOpSpec{
			Kind:         policy.GitOpCreateBranch,
			WorktreeRoot: worktreeRoot,
			TargetBranch: dest,
		})
	}
	if !isListOrQuery && len(positionals) > 0 {
		op.Kind = policy.GitOpCreateBranch
		return policy.ValidateGitOp(guard, policy.GitOpSpec{
			Kind:         policy.GitOpCreateBranch,
			WorktreeRoot: worktreeRoot,
			TargetBranch: positionals[0],
		})
	}
	return nil
}

func validateCheckoutSwitchSubcommand(
	guard policy.GitWorktreeGuardConfig, worktreeRoot string, op *policy.GitOpSpec, args []string,
) error {
	var created []string
	var isForceCreate bool
	for i := 0; i < len(args); i++ {
		a := strings.TrimSpace(args[i])
		if a == "--" {
			break
		}
		switch {
		case a == "-B" || a == "-C":
			isForceCreate = true
			if i+1 < len(args) {
				created = append(created, args[i+1])
				i++
			}
		case a == "-b" || a == "-c" || a == "--create" || a == "--force-create" || a == "--orphan":
			if a == "--force-create" {
				isForceCreate = true
			}
			if i+1 < len(args) {
				created = append(created, args[i+1])
				i++
			}
		case strings.HasPrefix(a, "-B") && len(a) > 2:
			isForceCreate = true
			created = append(created, a[2:])
		case strings.HasPrefix(a, "-C") && len(a) > 2:
			isForceCreate = true
			created = append(created, a[2:])
		case (strings.HasPrefix(a, "-b") || strings.HasPrefix(a, "-c")) && len(a) > 2:
			created = append(created, a[2:])
		case strings.HasPrefix(a, "--create="):
			created = append(created, strings.TrimPrefix(a, "--create="))
		case strings.HasPrefix(a, "--force-create="):
			isForceCreate = true
			created = append(created, strings.TrimPrefix(a, "--force-create="))
		case strings.HasPrefix(a, "--orphan="):
			created = append(created, strings.TrimPrefix(a, "--orphan="))
		}
	}
	if isForceCreate {
		return policy.ErrForcePushBlocked
	}
	if len(created) > 0 {
		op.Kind = policy.GitOpCreateBranch
		for _, br := range created {
			if err := policy.ValidateGitOp(guard, policy.GitOpSpec{
				Kind:         policy.GitOpCreateBranch,
				WorktreeRoot: worktreeRoot,
				TargetBranch: br,
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

func extractMergeTargets(args []string) []string {
	var targets []string
	skipNext := false
	afterDash := false
	for _, raw := range args {
		if skipNext {
			skipNext = false
			continue
		}
		a := strings.TrimSpace(raw)
		if a == "" {
			continue
		}
		if !afterDash {
			if a == "--" {
				afterDash = true
				continue
			}
			switch a {
			case "-m", "-F", "-s", "-X", "--strategy", "--strategy-option",
				"--into-name", "--cleanup", "--file", "--gpg-sign", "-S":
				skipNext = true
				continue
			}
			if strings.HasPrefix(a, "-") {
				continue
			}
		}
		targets = append(targets, a)
	}
	return targets
}

func firstGitSubcommand(args []string) (string, int) {
	skipNext := false
	for i, raw := range args {
		if skipNext {
			skipNext = false
			continue
		}
		a := strings.TrimSpace(raw)
		if a == "" {
			continue
		}
		if a == "--" {
			return "", -1
		}
		if a == "-c" || a == "-C" || a == "--git-dir" || a == "--work-tree" ||
			a == "--config-env" || a == "--exec-path" || a == "--namespace" {
			skipNext = true
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		return strings.ToLower(a), i
	}
	return "", -1
}

func (m *Manager) validateResolvedTarget(realRoot, resolved string, forWrite bool) error {
	if forWrite {
		if gitErr := m.checkCommonGitDirTarget(resolved); gitErr != nil {
			return fmt.Errorf("%w: %w", gitErr, policy.ErrPathEscapesWorktree)
		}
		if err := policy.ValidateProtectedGitPath(realRoot, resolved); err != nil {
			return err
		}
		return nil
	}
	return policy.ValidateWorktreePath(realRoot, resolved)
}

func (m *Manager) checkCommonGitDirTarget(resolved string) error {
	if m.commonGitDir == "" {
		return nil
	}
	if err := policy.ValidateWorktreePath(m.commonGitDir, resolved); err != nil {
		return nil
	}
	rel, err := filepath.Rel(m.commonGitDir, resolved)
	if err != nil {
		return policy.ErrForbiddenGitMetadataPath
	}
	slash := strings.ToLower(filepath.ToSlash(rel))
	if slash == "hooks" || strings.HasPrefix(slash, "hooks/") {
		return policy.ErrForbiddenGitHooksPath
	}
	if slash == "config" || strings.HasPrefix(slash, "config.") {
		return policy.ErrForbiddenGitConfigPath
	}
	return policy.ErrForbiddenGitMetadataPath
}

func stripWindowsDevicePrefix(p string) string {
	switch {
	case strings.HasPrefix(p, `\??\`):
		return strings.TrimPrefix(p, `\??\`)
	case strings.HasPrefix(p, `\\?\`):
		return strings.TrimPrefix(p, `\\?\`)
	default:
		return p
	}
}

func evalDeepestExisting(target string) (string, error) {
	clean := filepath.Clean(target)
	var tail []string
	curr := clean
	for {
		if _, err := os.Lstat(curr); err == nil {
			resolved, rerr := filepath.EvalSymlinks(curr)
			if rerr != nil {
				return "", rerr
			}
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return filepath.Clean(resolved), nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(curr)
		if parent == curr {
			return clean, nil
		}
		tail = append(tail, filepath.Base(curr))
		curr = parent
	}
}

func detectGitCommonDir(ctx context.Context, repoRoot string) (string, error) {
	out, err := runGitRaw(ctx, repoRoot, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", fmt.Errorf("not a git repository: %w", err)
	}
	dir := strings.TrimSpace(string(out))
	if dir == "" {
		return "", errors.New("empty git common dir")
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(repoRoot, dir)
	}
	dir = filepath.Clean(dir)
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = filepath.Clean(resolved)
	}
	return dir, nil
}

func runGitRaw(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	procutil.HideWindow(cmd)
	cmd.Dir = dir
	cmd.Env = sanitizedGitEnv(os.Environ())
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

func sanitizedGitEnv(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			continue
		}
		key := strings.ToUpper(kv[:eq])
		if isBlockedGitEnvKey(key) {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func isBlockedGitEnvKey(upperKey string) bool {
	switch upperKey {
	case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE",
		"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
		"GIT_CONFIG", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT",
		"GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM", "GIT_EXEC_PATH",
		"GIT_TEMPLATE_DIR", "GIT_SSH", "GIT_SSH_COMMAND",
		"GIT_ASKPASS", "SSH_ASKPASS", "GIT_EXTERNAL_DIFF":
		return true
	}
	return strings.HasPrefix(upperKey, "GIT_CONFIG_KEY_") ||
		strings.HasPrefix(upperKey, "GIT_CONFIG_VALUE_")
}

func sanitizeSegment(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "." || s == ".." || strings.Contains(s, "..") {
		return "", errors.New("empty or traversal segment")
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
		default:
			return "", fmt.Errorf("unsupported character %q", r)
		}
	}
	clean := strings.Trim(b.String(), ".")
	if clean == "" || strings.EqualFold(clean, ".git") {
		return "", errors.New("reserved or empty segment")
	}
	return clean, nil
}

func parseWorktreePorcelain(raw string) []GitWorktreeInfo {
	var list []GitWorktreeInfo
	var cur *GitWorktreeInfo
	flush := func() {
		if cur != nil && cur.Path != "" {
			list = append(list, *cur)
		}
		cur = nil
	}
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			flush()
			continue
		}
		switch {
		case strings.HasPrefix(line, "worktree "):
			flush()
			cur = &GitWorktreeInfo{Path: strings.TrimPrefix(line, "worktree ")}
		case cur != nil && strings.HasPrefix(line, "HEAD "):
			cur.Head = strings.TrimPrefix(line, "HEAD ")
		case cur != nil && strings.HasPrefix(line, "branch "):
			cur.Branch = strings.TrimPrefix(line, "branch ")
		case cur != nil && line == "bare":
			cur.Bare = true
		}
	}
	flush()
	return list
}

func newShortID() string {
	var buf [4]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano()&0xffffffff)
	}
	return hex.EncodeToString(buf[:])
}
