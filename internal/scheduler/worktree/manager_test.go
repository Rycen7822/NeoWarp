package worktree

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
)

func initTestRepoWithRemote(t *testing.T) (repoDir, bareRemote string) {
	t.Helper()
	root := t.TempDir()
	bareRemote = filepath.Join(root, "remote.git")
	repoDir = filepath.Join(root, "repo")

	mustGit(t, root, "init", "--bare", bareRemote)
	mustGit(t, root, "init", "-b", "main", repoDir)
	mustGit(t, repoDir, "config", "user.name", "NeoWarp Test")
	mustGit(t, repoDir, "config", "user.email", "test@neowarp.local")
	mustGit(t, repoDir, "remote", "add", "origin", bareRemote)

	readme := filepath.Join(repoDir, "README.md")
	if err := os.WriteFile(readme, []byte("# NeoWarp Test Repo\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	mustGit(t, repoDir, "add", "README.md")
	mustGit(t, repoDir, "commit", "-m", "initial commit")
	mustGit(t, repoDir, "push", "-u", "origin", "main")
	return repoDir, bareRemote
}

func mustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s in %s failed: %v\n%s", strings.Join(args, " "), dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestParallelWorktreesEditCommitPushAndCleanup(t *testing.T) {
	repoDir, bareRemote := initTestRepoWithRemote(t)
	wtBase := filepath.Join(t.TempDir(), "wt-pool")

	cfg := DefaultConfig(repoDir)
	cfg.WorktreeBaseDir = wtBase
	mgr, err := NewManager(cfg)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	ctx := context.Background()

	wt1, err := mgr.Create(ctx, CreateRequest{GoalID: "goal-alpha", TaskID: "task-1"})
	if err != nil {
		t.Fatalf("Create wt1: %v", err)
	}
	wt2, err := mgr.Create(ctx, CreateRequest{GoalID: "goal-alpha", TaskID: "task-2"})
	if err != nil {
		t.Fatalf("Create wt2: %v", err)
	}

	if wt1.Branch != "neowarp/auto/goal-alpha/task-1" {
		t.Fatalf("wt1 branch = %q", wt1.Branch)
	}
	if wt2.Branch != "neowarp/auto/goal-alpha/task-2" {
		t.Fatalf("wt2 branch = %q", wt2.Branch)
	}
	if wt1.Path == wt2.Path {
		t.Fatalf("worktrees must be isolated, got identical path %q", wt1.Path)
	}

	if _, err := mgr.Create(ctx, CreateRequest{GoalID: "goal-alpha", TaskID: "task-3"}); !errors.Is(err, ErrSlotLimitReached) {
		t.Fatalf("expected ErrSlotLimitReached on 3rd agent slot, got %v", err)
	}
	usage := mgr.SlotsInUse()
	if usage.AgentInUse != 2 || usage.AgentLimit != 2 || usage.HeavyTestLimit != 1 {
		t.Fatalf("unexpected slot usage: %+v", usage)
	}

	heavyLease, err := mgr.TryAcquireHeavyTestSlot()
	if err != nil {
		t.Fatalf("TryAcquireHeavyTestSlot: %v", err)
	}
	if _, err := mgr.TryAcquireHeavyTestSlot(); !errors.Is(err, ErrSlotLimitReached) {
		t.Fatalf("expected ErrSlotLimitReached on 2nd heavy test slot, got %v", err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	go func() {
		time.Sleep(30 * time.Millisecond)
		heavyLease.Release()
	}()
	heavyLease2, err := mgr.AcquireHeavyTestSlot(waitCtx)
	if err != nil {
		t.Fatalf("AcquireHeavyTestSlot after release: %v", err)
	}
	heavyLease2.Release()

	var wg sync.WaitGroup
	errCh := make(chan error, 2)
	runAgent := func(wt *Worktree, relFile, content, msg string) {
		defer wg.Done()
		if _, wErr := mgr.SafeWriteFile(wt, relFile, []byte(content), 0o644); wErr != nil {
			errCh <- wErr
			return
		}
		if _, cErr := mgr.StageAndCommit(ctx, wt, msg, relFile); cErr != nil {
			errCh <- cErr
			return
		}
		if _, pErr := mgr.Push(ctx, wt, "origin", wt.Branch); pErr != nil {
			errCh <- pErr
			return
		}
	}
	wg.Add(2)
	go runAgent(wt1, "pkg/alpha.txt", "from agent 1\n", "agent 1 work")
	go runAgent(wt2, "pkg/beta.txt", "from agent 2\n", "agent 2 work")
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatalf("parallel worktree operation failed: %v", e)
	}

	refs := mustGit(t, bareRemote, "for-each-ref", "--format=%(refname:short)")
	if !strings.Contains(refs, wt1.Branch) || !strings.Contains(refs, wt2.Branch) {
		t.Fatalf("expected both automation branches pushed to remote, got:\n%s", refs)
	}
	if _, err := os.Stat(filepath.Join(repoDir, "pkg", "alpha.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("main repo working tree must remain isolated from agent worktrees")
	}

	if err := mgr.CleanupAll(ctx, false); err != nil {
		t.Fatalf("CleanupAll: %v", err)
	}
	if usage := mgr.SlotsInUse(); usage.AgentInUse != 0 {
		t.Fatalf("slots not released after cleanup: %+v", usage)
	}
	if _, err := os.Stat(wt1.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("wt1 directory still exists after cleanup: %v", err)
	}
	if _, err := os.Stat(wt2.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("wt2 directory still exists after cleanup: %v", err)
	}
	wt3, err := mgr.Create(ctx, CreateRequest{GoalID: "goal-beta", TaskID: "task-3"})
	if err != nil {
		t.Fatalf("Create wt3 after cleanup: %v", err)
	}
	if err := mgr.Remove(ctx, wt3.ID, true); err != nil {
		t.Fatalf("Remove wt3 with deleteBranch: %v", err)
	}
	list, err := mgr.ListGitWorktrees(ctx)
	if err != nil {
		t.Fatalf("ListGitWorktrees: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("expected only primary repo worktree after cleanup, got %d: %+v", len(list), list)
	}
}

func TestAdversarialGitAndWorktreeEscapeGuards(t *testing.T) {
	repoDir, _ := initTestRepoWithRemote(t)
	wtBase := filepath.Join(t.TempDir(), "wt-sec")

	cfg := DefaultConfig(repoDir)
	cfg.WorktreeBaseDir = wtBase
	mgr, err := NewManager(cfg)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	ctx := context.Background()
	wt, err := mgr.Create(ctx, CreateRequest{GoalID: "sec", TaskID: "adversarial"})
	if err != nil {
		t.Fatalf("Create wt: %v", err)
	}
	defer func() { _ = mgr.CleanupAll(ctx, true) }()

	gitAttacks := []struct {
		path string
		want error
	}{
		{".git/hooks/pre-commit", policy.ErrForbiddenGitHooksPath},
		{".GIT/HOOKS/post-checkout", policy.ErrForbiddenGitHooksPath},
		{".git/config", policy.ErrForbiddenGitConfigPath},
		{".git/config.worktree", policy.ErrForbiddenGitConfigPath},
		{".git", policy.ErrForbiddenGitMetadataPath},
	}
	for _, tc := range gitAttacks {
		if _, err := mgr.SafeWriteFile(wt, tc.path, []byte("#!/bin/sh\necho pwn\n"), 0o755); !errors.Is(err, tc.want) {
			t.Errorf("SafeWriteFile(%q) = %v, want %v", tc.path, err, tc.want)
		}
	}

	outsideFile := filepath.Join(filepath.Dir(wt.Path), "escaped-outside.txt")
	escapePaths := []string{
		"../escaped-outside.txt",
		"sub/../../escaped-outside.txt",
		outsideFile,
		filepath.Join(repoDir, ".git", "hooks", "pre-commit"),
		filepath.Join(repoDir, ".git", "config"),
	}
	for _, p := range escapePaths {
		if _, err := mgr.SafeWriteFile(wt, p, []byte("evil"), 0o644); !errors.Is(err, policy.ErrPathEscapesWorktree) {
			t.Errorf("SafeWriteFile escape(%q) = %v, want ErrPathEscapesWorktree", p, err)
		}
	}

	outsideDir := t.TempDir()
	hookTarget := filepath.Join(repoDir, ".git", "hooks", "pre-commit")
	cfgTarget := filepath.Join(repoDir, ".git", "config")
	symlinkCreated := false

	hookLink := filepath.Join(wt.Path, "evil-hook-link")
	if err := os.Symlink(hookTarget, hookLink); err == nil {
		symlinkCreated = true
		if _, wErr := mgr.SafeWriteFile(wt, "evil-hook-link", []byte("pwn"), 0o755); !errors.Is(wErr, policy.ErrForbiddenGitHooksPath) &&
			!errors.Is(wErr, policy.ErrPathEscapesWorktree) {
			t.Fatalf("symlink to .git/hooks was not blocked: %v", wErr)
		}
	}
	cfgLink := filepath.Join(wt.Path, "evil-cfg-link")
	if err := os.Symlink(cfgTarget, cfgLink); err == nil {
		symlinkCreated = true
		if _, wErr := mgr.SafeWriteFile(wt, "evil-cfg-link", []byte("pwn"), 0o644); !errors.Is(wErr, policy.ErrForbiddenGitConfigPath) &&
			!errors.Is(wErr, policy.ErrPathEscapesWorktree) {
			t.Fatalf("symlink to .git/config was not blocked: %v", wErr)
		}
	}
	dirLink := filepath.Join(wt.Path, "evil-dir-link")
	if err := os.Symlink(outsideDir, dirLink); err == nil {
		symlinkCreated = true
		if _, wErr := mgr.SafeWriteFile(wt, "evil-dir-link/pwn.txt", []byte("pwn"), 0o644); !errors.Is(wErr, policy.ErrPathEscapesWorktree) {
			t.Fatalf("symlink to outside dir was not blocked: %v", wErr)
		}
	}
	if !symlinkCreated && runtime.GOOS == "windows" {
		junctionPath := filepath.Join(wt.Path, "evil-junction")
		cmd := exec.Command("cmd", "/c", "mklink", "/J", junctionPath, filepath.Join(repoDir, ".git", "hooks"))
		if out, jErr := cmd.CombinedOutput(); jErr == nil {
			if _, wErr := mgr.SafeWriteFile(wt, "evil-junction/pre-commit", []byte("pwn"), 0o755); !errors.Is(wErr, policy.ErrForbiddenGitHooksPath) &&
				!errors.Is(wErr, policy.ErrPathEscapesWorktree) {
				t.Fatalf("Windows junction to .git/hooks was not blocked: %v", wErr)
			}
			_ = os.Remove(junctionPath)
		} else {
			t.Logf("junction fallback skipped: %v (%s)", jErr, strings.TrimSpace(string(out)))
		}
	}

	if _, err := mgr.ExecGit(ctx, wt, policy.GitOpSpec{
		Kind:            policy.GitOpEditFile,
		TargetPaths:     []string{"innocent.sh"},
		RealTargetPaths: []string{filepath.Join(wt.Path, ".git", "hooks", "pre-commit")},
	}, "status"); !errors.Is(err, policy.ErrForbiddenGitHooksPath) {
		t.Fatalf("ExecGit with RealTargetPaths into .git/hooks = %v, want ErrForbiddenGitHooksPath", err)
	}

	forceCases := [][]string{
		{"--force"},
		{"-f"},
		{"--force-with-lease"},
		{"-fu"},
	}
	for _, extra := range forceCases {
		if _, err := mgr.Push(ctx, wt, "origin", wt.Branch, extra...); !errors.Is(err, policy.ErrForcePushBlocked) {
			t.Errorf("Push with %v = %v, want ErrForcePushBlocked", extra, err)
		}
	}
	if _, err := mgr.Push(ctx, wt, "origin", "+HEAD:"+wt.Branch); !errors.Is(err, policy.ErrForcePushBlocked) {
		t.Errorf("Push with +refspec = %v, want ErrForcePushBlocked", err)
	}

	for _, br := range []string{"main", "refs/heads/main", "master", "release/v1.0", "production"} {
		if _, err := mgr.Push(ctx, wt, "origin", br); !errors.Is(err, policy.ErrProtectedBranchPushBlocked) {
			t.Errorf("Push to protected branch %q = %v, want ErrProtectedBranchPushBlocked", br, err)
		}
	}
	if _, err := mgr.Push(ctx, wt, "origin", "", "--all"); !errors.Is(err, policy.ErrProtectedBranchPushBlocked) {
		t.Errorf("Push --all = %v, want ErrProtectedBranchPushBlocked", err)
	}
	if _, err := mgr.Push(ctx, wt, "origin", "feature/no-prefix"); !errors.Is(err, policy.ErrBranchPrefixRequired) {
		t.Errorf("Push to non-prefixed branch = %v, want ErrBranchPrefixRequired", err)
	}
	if _, err := mgr.DeleteBranch(ctx, wt, "main"); !errors.Is(err, policy.ErrProtectedBranchPushBlocked) {
		t.Errorf("DeleteBranch(main) = %v, want ErrProtectedBranchPushBlocked", err)
	}

	if _, err := mgr.ExecGit(ctx, wt, policy.GitOpSpec{
		Kind: policy.GitOpCommit,
	}, "-c", "core.hooksPath=/tmp/evil", "status"); !errors.Is(err, policy.ErrForbiddenGitConfigOverride) {
		t.Errorf("git -c core.hooksPath = %v, want ErrForbiddenGitConfigOverride", err)
	}
	if _, err := mgr.ExecGit(ctx, wt, policy.GitOpSpec{
		Kind: policy.GitOpRead,
	}, "-C", outsideDir, "status"); !errors.Is(err, policy.ErrPathEscapesWorktree) {
		t.Errorf("git -C outside = %v, want ErrPathEscapesWorktree", err)
	}
	if _, err := mgr.ExecGit(ctx, wt, policy.GitOpSpec{
		Kind: policy.GitOpRead,
	}, "config", "core.hooksPath", "/tmp/evil"); !errors.Is(err, policy.ErrForbiddenGitConfigPath) {
		t.Errorf("git config mutation = %v, want ErrForbiddenGitConfigPath", err)
	}
	if _, err := mgr.ExecGit(ctx, wt, policy.GitOpSpec{
		Kind: policy.GitOpRead,
	}, "push", "--force", "origin", "main"); !errors.Is(err, policy.ErrForcePushBlocked) {
		t.Errorf("disguised force push under GitOpRead = %v, want ErrForcePushBlocked", err)
	}

	if _, err := mgr.ExecGit(ctx, wt, policy.GitOpSpec{
		Kind:         policy.GitOpDeleteBranch,
		TargetBranch: "neowarp/auto/sec/ok",
	}, "branch", "-D", "main"); !errors.Is(err, policy.ErrProtectedBranchPushBlocked) {
		t.Errorf("divergent branch -D main = %v, want ErrProtectedBranchPushBlocked", err)
	}
	if _, err := mgr.ExecGit(ctx, wt, policy.GitOpSpec{
		Kind: policy.GitOpCreateBranch,
	}, "branch", "-f", "main"); !errors.Is(err, policy.ErrForcePushBlocked) {
		t.Errorf("branch -f main = %v, want ErrForcePushBlocked", err)
	}
	if _, err := mgr.ExecGit(ctx, wt, policy.GitOpSpec{
		Kind: policy.GitOpCreateBranch,
	}, "branch", "feature/unprefixed"); !errors.Is(err, policy.ErrBranchPrefixRequired) {
		t.Errorf("branch feature/unprefixed = %v, want ErrBranchPrefixRequired", err)
	}
	if _, err := mgr.ExecGit(ctx, wt, policy.GitOpSpec{
		Kind: policy.GitOpCreateBranch,
	}, "checkout", "-b", "main"); !errors.Is(err, policy.ErrProtectedBranchPushBlocked) {
		t.Errorf("checkout -b main = %v, want ErrProtectedBranchPushBlocked", err)
	}
	if _, err := mgr.ExecGit(ctx, wt, policy.GitOpSpec{
		Kind: policy.GitOpCreateBranch,
	}, "switch", "-c", "main"); !errors.Is(err, policy.ErrProtectedBranchPushBlocked) {
		t.Errorf("switch -c main = %v, want ErrProtectedBranchPushBlocked", err)
	}
	if _, err := mgr.ExecGit(ctx, wt, policy.GitOpSpec{
		Kind: policy.GitOpCreateBranch,
	}, "switch", "-C", "neowarp/auto/sec/forced"); !errors.Is(err, policy.ErrForcePushBlocked) {
		t.Errorf("switch -C forced = %v, want ErrForcePushBlocked", err)
	}
	if _, err := mgr.ExecGit(ctx, wt, policy.GitOpSpec{
		Kind:         policy.GitOpMerge,
		TargetBranch: "neowarp/auto/sec/ok",
	}, "merge", "main"); !errors.Is(err, policy.ErrProtectedBranchPushBlocked) {
		t.Errorf("divergent merge main = %v, want ErrProtectedBranchPushBlocked", err)
	}
	forged := *wt
	forged.Path = filepath.Dir(wt.Path)
	if _, err := mgr.SafeWriteFile(&forged, "../escaped.txt", []byte("x"), 0o644); !errors.Is(err, policy.ErrPathEscapesWorktree) {
		t.Errorf("forged wt.Path escape = %v, want ErrPathEscapesWorktree", err)
	}
	if headRef := mustGit(t, repoDir, "rev-parse", "--verify", "refs/heads/main"); headRef == "" {
		t.Fatal("protected branch main must still exist after adversarial ExecGit attempts")
	}
}

func TestRemoveWithCanceledContextPreservesStateAndAllowsCleanRetry(t *testing.T) {
	repoDir, _ := initTestRepoWithRemote(t)
	cfg := DefaultConfig(repoDir)
	cfg.WorktreeBaseDir = filepath.Join(t.TempDir(), "wt-cancel")
	mgr, err := NewManager(cfg)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	ctx := context.Background()
	wt, err := mgr.Create(ctx, CreateRequest{GoalID: "goal-cancel", TaskID: "t1"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := mgr.Remove(canceledCtx, wt.ID, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("Remove with canceled ctx = %v, want context.Canceled", err)
	}
	if len(mgr.List()) != 1 || mgr.SlotsInUse().AgentInUse != 1 {
		t.Fatalf("canceled Remove must not detach worktree or slot: list=%d slots=%+v", len(mgr.List()), mgr.SlotsInUse())
	}
	if _, err := os.Stat(wt.Path); err != nil {
		t.Fatalf("canceled Remove must not delete worktree dir: %v", err)
	}
	gitWTs, err := mgr.ListGitWorktrees(ctx)
	if err != nil || len(gitWTs) != 2 {
		t.Fatalf("expected primary + managed worktree after canceled Remove, got %d (%v)", len(gitWTs), err)
	}

	if err := mgr.Remove(ctx, wt.ID, true); err != nil {
		t.Fatalf("retry Remove with active ctx: %v", err)
	}
	if len(mgr.List()) != 0 || mgr.SlotsInUse().AgentInUse != 0 {
		t.Fatalf("after active Remove: list=%d slots=%+v", len(mgr.List()), mgr.SlotsInUse())
	}
	gitWTs, err = mgr.ListGitWorktrees(ctx)
	if err != nil || len(gitWTs) != 1 {
		t.Fatalf("expected only primary worktree after retry Remove, got %d (%v)", len(gitWTs), err)
	}
}
