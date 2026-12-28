package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Rycen7822/NeoWarp/core/workspace"
)

func runGitFixture(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %s failed: %v\nstderr: %s", strings.Join(args, " "), err, stderr.String())
	}
	return stdout.String()
}

func writeFixtureFile(t *testing.T, root, rel string, content []byte) {
	t.Helper()
	abs := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", abs, err)
	}
	if err := os.WriteFile(abs, content, 0o644); err != nil {
		t.Fatalf("write %s: %v", abs, err)
	}
}

func initTestRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.email", "test@neowarp.dev"},
		{"config", "user.name", "NeoWarp Test"},
		{"config", "commit.gpgsign", "false"},
		{"config", "core.autocrlf", "false"},
	} {
		runGitFixture(t, root, args...)
	}
	return root
}

func findDiffByPath(diffs []workspace.FileDiff, p string) (workspace.FileDiff, bool) {
	for _, d := range diffs {
		if d.Path == p {
			return d, true
		}
	}
	return workspace.FileDiff{}, false
}

func TestLocalServiceStatusDiffWorktreeRenameAndShowBlob(t *testing.T) {
	ctx := context.Background()
	root := initTestRepo(t)
	svc := NewLocalService()

	writeFixtureFile(t, root, "README.md", []byte("line 1\nline 2\nline 3\n"))
	writeFixtureFile(t, root, "old_name.go", []byte("package demo\n\nfunc Hello() string {\n\treturn \"hi\"\n}\n"))
	writeFixtureFile(t, root, "pure_rename.txt", []byte("unchanged content\nline two\n"))
	writeFixtureFile(t, root, "remove_me.txt", []byte("bye\n"))
	writeFixtureFile(t, root, "asset.bin", []byte{0x89, 0x50, 0x4E, 0x47, 0x00, 0x01, 0x02})
	runGitFixture(t, root, "add", ".")
	runGitFixture(t, root, "commit", "-m", "initial")

	writeFixtureFile(t, root, "README.md", []byte("line 1\nline 2 edited\nline 3\nline 4\n"))
	runGitFixture(t, root, "mv", "old_name.go", "new_name.go")
	writeFixtureFile(t, root, "new_name.go", []byte("package demo\n\nfunc Hello() string {\n\treturn \"hello\"\n}\n"))
	runGitFixture(t, root, "mv", "pure_rename.txt", "moved.txt")
	if err := os.Remove(filepath.Join(root, "remove_me.txt")); err != nil {
		t.Fatalf("remove remove_me.txt: %v", err)
	}
	writeFixtureFile(t, root, "asset.bin", []byte{0x89, 0x50, 0x4E, 0x47, 0x00, 0x09, 0x0A, 0x0B})
	writeFixtureFile(t, root, "staged_new.go", []byte("package demo\n// staged\n"))
	runGitFixture(t, root, "add", "staged_new.go")
	writeFixtureFile(t, root, "untracked/note.txt", []byte("alpha\nbeta\n"))
	writeFixtureFile(t, root, "untracked/empty.txt", []byte{})
	writeFixtureFile(t, root, "untracked/blob.dat", []byte{0x01, 0x00, 0x02})

	st, err := svc.Status(ctx, root)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if st.Branch != "main" {
		t.Fatalf("Branch = %q, want main", st.Branch)
	}

	var sawRenamed, sawUntracked bool
	for _, e := range st.Entries {
		if e.Path == "moved.txt" && e.Index == 'R' && e.OrigPath == "pure_rename.txt" {
			sawRenamed = true
		}
		if e.Path == "untracked/note.txt" && e.Index == '?' && e.Worktree == '?' {
			sawUntracked = true
		}
	}
	if !sawRenamed {
		t.Fatalf("Status missing renamed entry moved.txt <- pure_rename.txt: %+v", st.Entries)
	}
	if !sawUntracked {
		t.Fatalf("Status missing untracked/note.txt: %+v", st.Entries)
	}

	diffs, err := svc.DiffWorktree(ctx, root)
	if err != nil {
		t.Fatalf("DiffWorktree: %v", err)
	}

	readme, ok := findDiffByPath(diffs, "README.md")
	if !ok || readme.Additions != 2 || readme.Deletions != 1 || !strings.Contains(readme.Patch, "+line 2 edited") {
		t.Fatalf("README.md diff = %+v (ok=%v), want +2 -1", readme, ok)
	}

	renamed, ok := findDiffByPath(diffs, "new_name.go")
	if !ok || renamed.OrigPath != "old_name.go" || renamed.Additions != 1 || renamed.Deletions != 1 {
		t.Fatalf("new_name.go rename diff = %+v (ok=%v), want orig=old_name.go +1 -1", renamed, ok)
	}

	pureMoved, ok := findDiffByPath(diffs, "moved.txt")
	if !ok || pureMoved.OrigPath != "pure_rename.txt" || pureMoved.Additions != 0 || pureMoved.Deletions != 0 {
		t.Fatalf("moved.txt pure rename = %+v (ok=%v), want orig=pure_rename.txt +0 -0", pureMoved, ok)
	}

	removed, ok := findDiffByPath(diffs, "remove_me.txt")
	if !ok || removed.Additions != 0 || removed.Deletions != 1 {
		t.Fatalf("remove_me.txt diff = %+v (ok=%v), want +0 -1", removed, ok)
	}

	binDiff, ok := findDiffByPath(diffs, "asset.bin")
	if !ok || !binDiff.Binary || binDiff.Patch != "" {
		t.Fatalf("asset.bin diff = %+v (ok=%v), want Binary=true", binDiff, ok)
	}

	stagedNew, ok := findDiffByPath(diffs, "staged_new.go")
	if !ok || stagedNew.Additions != 2 || stagedNew.Deletions != 0 {
		t.Fatalf("staged_new.go diff = %+v (ok=%v), want +2 -0", stagedNew, ok)
	}

	untrackedNote, ok := findDiffByPath(diffs, "untracked/note.txt")
	if !ok || untrackedNote.Additions != 2 || untrackedNote.Deletions != 0 ||
		!strings.Contains(untrackedNote.Patch, "+alpha") || !strings.Contains(untrackedNote.Patch, "+beta") {
		t.Fatalf("untracked/note.txt diff = %+v (ok=%v), want +2 -0", untrackedNote, ok)
	}

	untrackedEmpty, ok := findDiffByPath(diffs, "untracked/empty.txt")
	if !ok || untrackedEmpty.Additions != 0 || untrackedEmpty.Binary || untrackedEmpty.Truncated {
		t.Fatalf("untracked/empty.txt diff = %+v (ok=%v)", untrackedEmpty, ok)
	}

	untrackedBin, ok := findDiffByPath(diffs, "untracked/blob.dat")
	if !ok || !untrackedBin.Binary {
		t.Fatalf("untracked/blob.dat diff = %+v (ok=%v), want Binary=true", untrackedBin, ok)
	}

	blob, err := svc.ShowBlob(ctx, root, "HEAD:README.md")
	if err != nil {
		t.Fatalf("ShowBlob: %v", err)
	}
	if string(blob) != "line 1\nline 2\nline 3\n" {
		t.Fatalf("ShowBlob = %q, want original HEAD content", string(blob))
	}
}

func TestLocalServiceDiffMergeBaseAndMissingBaseError(t *testing.T) {
	ctx := context.Background()
	root := initTestRepo(t)
	svc := NewLocalService()

	writeFixtureFile(t, root, "app.go", []byte("base\n"))
	writeFixtureFile(t, root, "main_only.go", []byte("v1\n"))
	runGitFixture(t, root, "add", ".")
	runGitFixture(t, root, "commit", "-m", "base")
	baseSHA := strings.TrimSpace(runGitFixture(t, root, "rev-parse", "HEAD"))

	runGitFixture(t, root, "checkout", "-b", "feature")
	writeFixtureFile(t, root, "app.go", []byte("base\nfeature-commit\n"))
	runGitFixture(t, root, "commit", "-am", "feature commit")

	runGitFixture(t, root, "checkout", "main")
	writeFixtureFile(t, root, "main_only.go", []byte("v1\nmain-only-advance\n"))
	runGitFixture(t, root, "commit", "-am", "main advance")

	runGitFixture(t, root, "checkout", "feature")
	writeFixtureFile(t, root, "app.go", []byte("base\nfeature-commit\nworktree-edit\n"))
	writeFixtureFile(t, root, "scratch.txt", []byte("new-untracked\n"))

	mb, err := svc.MergeBase(ctx, root, "main")
	if err != nil {
		t.Fatalf("MergeBase(main): %v", err)
	}
	if mb != baseSHA {
		t.Fatalf("MergeBase(main) = %q, want %q", mb, baseSHA)
	}

	diffs, err := svc.DiffMergeBase(ctx, root, "main")
	if err != nil {
		t.Fatalf("DiffMergeBase(main): %v", err)
	}

	if unexpected, found := findDiffByPath(diffs, "main_only.go"); found {
		t.Fatalf("DiffMergeBase included commit only on main: %+v", unexpected)
	}
	appDiff, ok := findDiffByPath(diffs, "app.go")
	if !ok || appDiff.Additions != 2 || appDiff.Deletions != 0 {
		t.Fatalf("app.go merge-base diff = %+v (ok=%v), want +2 -0", appDiff, ok)
	}
	untracked, ok := findDiffByPath(diffs, "scratch.txt")
	if !ok || untracked.Additions != 1 || untracked.Deletions != 0 {
		t.Fatalf("scratch.txt merge-base diff = %+v (ok=%v), want +1 -0", untracked, ok)
	}

	if _, err := svc.DiffMergeBase(ctx, root, "does-not-exist"); err == nil {
		t.Fatal("DiffMergeBase(does-not-exist) succeeded, want error")
	}

	runGitFixture(t, root, "checkout", "--detach", "HEAD")
	st, err := svc.Status(ctx, root)
	if err != nil {
		t.Fatalf("Status(detached): %v", err)
	}
	if st.Branch == "" || st.Branch == "HEAD" {
		t.Fatalf("detached Status Branch = %q, want short SHA", st.Branch)
	}
}

func TestLocalServiceUnbornHeadAndBoundedOversizedCollapse(t *testing.T) {
	ctx := context.Background()
	root := initTestRepo(t)

	svc, err := NewService(Options{
		Host: workspace.Host{Kind: workspace.HostLocal, ID: "local"},
		Limits: SizeLimits{
			MaxDiffBytes:            4096,
			MaxReasonableDiffBytes:  2048,
			MaxCharsPerLine:         120,
			DiffLineRenderLimit:     50,
			DeletionLineRenderLimit: 40,
			AutoCollapseLines:       10,
			ContextLines:            3,
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	writeFixtureFile(t, root, "small.go", []byte("package a\nfunc A() {}\n"))
	runGitFixture(t, root, "add", "small.go")
	writeFixtureFile(t, root, "huge.txt", bytes.Repeat([]byte("0123456789abcdef\n"), 400))

	st, err := svc.Status(ctx, root)
	if err != nil {
		t.Fatalf("unborn Status: %v", err)
	}
	if st.Branch != "main" {
		t.Fatalf("unborn Branch = %q, want main", st.Branch)
	}

	diffs, err := svc.DiffWorktree(ctx, root)
	if err != nil {
		t.Fatalf("unborn DiffWorktree: %v", err)
	}
	small, ok := findDiffByPath(diffs, "small.go")
	if !ok || small.Truncated || small.Additions != 2 {
		t.Fatalf("small.go diff = %+v (ok=%v), want +2 non-truncated", small, ok)
	}
	huge, ok := findDiffByPath(diffs, "huge.txt")
	if !ok || !huge.Truncated || huge.Patch != "" {
		t.Fatalf("huge.txt diff = %+v (ok=%v), want Truncated=true empty patch", huge, ok)
	}
	if dec := svc.EvaluateCollapse(huge); dec.SizeClass != DiffSizeUnrenderable || !dec.AutoCollapse {
		t.Fatalf("EvaluateCollapse(huge) = %+v, want Unrenderable + AutoCollapse", dec)
	}

	writeFixtureFile(t, root, "tracked_huge.txt", []byte("start\n"))
	runGitFixture(t, root, "add", "small.go", "tracked_huge.txt")
	runGitFixture(t, root, "commit", "-m", "base")

	writeFixtureFile(t, root, "small.go", []byte("package a\nfunc A() int { return 1 }\n"))
	writeFixtureFile(t, root, "tracked_huge.txt", bytes.Repeat([]byte("abcdefghij0123456789\n"), 300))

	diffs, err = svc.DiffWorktree(ctx, root)
	if err != nil {
		t.Fatalf("DiffWorktree(with oversized tracked): %v", err)
	}
	small, ok = findDiffByPath(diffs, "small.go")
	if !ok || small.Truncated || !strings.Contains(small.Patch, "return 1") {
		t.Fatalf("small.go should remain intact beside oversized file: %+v", small)
	}
	trackedHuge, ok := findDiffByPath(diffs, "tracked_huge.txt")
	if !ok || !trackedHuge.Truncated || trackedHuge.Patch != "" {
		t.Fatalf("tracked_huge.txt = %+v, want Truncated=true", trackedHuge)
	}

	runGitFixture(t, root, "add", "tracked_huge.txt")
	runGitFixture(t, root, "commit", "-m", "huge blob")
	if _, err := svc.ShowBlob(ctx, root, "HEAD:tracked_huge.txt"); !errors.Is(err, workspace.ErrReviewTooLarge) {
		t.Fatalf("ShowBlob oversized err = %v, want ErrReviewTooLarge", err)
	}
}

func TestEvaluateDiffSizeAndAutogeneratedHeuristics(t *testing.T) {
	limits := DefaultSizeLimits()

	normal := workspace.FileDiff{
		Path:      "internal/app/handler.go",
		Patch:     "diff --git a/internal/app/handler.go b/internal/app/handler.go\n@@ -1,1 +1,2 @@\n package app\n+// ok\n",
		Additions: 1,
	}
	if dec := EvaluateDiffSize(normal, limits); dec.AutoCollapse || dec.SizeClass != DiffSizeNormal {
		t.Fatalf("normal diff decision = %+v, want Normal/expanded", dec)
	}

	for _, p := range []string{
		"go.sum",
		"web/package-lock.json",
		"Cargo.lock",
		"proto/api.pb.generated.go",
		"api/types.gen.ts",
		"dist/app.min.js",
		"src/__generated__/schema.ts",
		"codegen/client.go",
		"logs/run.log",
	} {
		dec := EvaluateDiffSize(workspace.FileDiff{
			Path:      p,
			Patch:     "@@ -1,1 +1,2 @@\n a\n+b\n",
			Additions: 1,
		}, limits)
		if !dec.AutoGenerated || !dec.AutoCollapse {
			t.Fatalf("path %q decision = %+v, want AutoGenerated+AutoCollapse", p, dec)
		}
	}

	headerGen := workspace.FileDiff{
		Path:      "internal/rpc/types.go",
		Patch:     "@@ -1,1 +1,2 @@\n+// Code generated by protoc-gen-go. DO NOT EDIT.\n package rpc\n",
		Additions: 1,
	}
	if dec := EvaluateDiffSize(headerGen, limits); !dec.AutoGenerated || !dec.AutoCollapse {
		t.Fatalf("generated header decision = %+v, want AutoGenerated+AutoCollapse", dec)
	}

	manyLines := workspace.FileDiff{
		Path:      "big.go",
		Patch:     "@@ -1,1 +1,1005 @@\n+x\n",
		Additions: 1005,
	}
	if dec := EvaluateDiffSize(manyLines, limits); !dec.AutoCollapse || dec.SizeClass != DiffSizeLarge {
		t.Fatalf("manyLines decision = %+v, want Large+AutoCollapse", dec)
	}

	longLine := workspace.FileDiff{
		Path:      "minified.json",
		Patch:     "@@ -0,0 +1,1 @@\n+" + strings.Repeat("a", MaxCharsPerLine+10) + "\n",
		Additions: 1,
	}
	if dec := EvaluateDiffSize(longLine, limits); !dec.AutoCollapse || dec.Reason != UnrenderableLineTooLong {
		t.Fatalf("longLine decision = %+v, want AutoCollapse + LineTooLong", dec)
	}

	heavyDel := workspace.FileDiff{
		Path:      "deleted.go",
		Patch:     "@@ -1,8001 +0,0 @@\n-x\n",
		Deletions: DeletionLineRenderLimit + 1,
	}
	if dec := EvaluateDiffSize(heavyDel, limits); dec.SizeClass != DiffSizeUnrenderable ||
		dec.Reason != UnrenderableDiffTooLarge || !dec.AutoCollapse {
		t.Fatalf("heavyDel decision = %+v, want Unrenderable DiffTooLarge", dec)
	}

	bin := workspace.FileDiff{Path: "logo.png", Binary: true}
	if dec := EvaluateDiffSize(bin, limits); dec.SizeClass != DiffSizeUnrenderable ||
		dec.Reason != UnrenderableBinary || !dec.AutoCollapse {
		t.Fatalf("binary decision = %+v, want UnrenderableBinary", dec)
	}
}

func TestWSLDirectScanRejectionAndRunnerDelegation(t *testing.T) {
	ctx := context.Background()

	if _, err := NewService(Options{
		Host: workspace.Host{Kind: workspace.HostWSL, ID: "Ubuntu", Distro: "Ubuntu"},
	}); !errors.Is(err, ErrRunnerRequired) {
		t.Fatalf("WSL without runner err = %v, want ErrRunnerRequired", err)
	}
	if _, err := NewService(Options{
		Host: workspace.Host{Kind: workspace.HostRemote, ID: "gpu-01"},
	}); !errors.Is(err, ErrRunnerRequired) {
		t.Fatalf("Remote without runner err = %v, want ErrRunnerRequired", err)
	}

	wslPaths := []string{
		`\\wsl$\Ubuntu\home\me\repo`,
		`\\WSL$\Ubuntu\home\me\repo`,
		`\\wsl.localhost\Ubuntu\home\me\repo`,
		`//wsl.localhost/Ubuntu/home/me/repo`,
		`\\?\UNC\wsl.localhost\Ubuntu\home\me\repo`,
		`\\?\UNC\wsl$\Ubuntu\home\me\repo`,
	}

	localSvc := NewLocalService()
	var calls []ExecRequest
	stubRunner := RunnerExecutorFunc(func(_ context.Context, req ExecRequest) (ExecResult, error) {
		calls = append(calls, req)
		return ExecResult{}, nil
	})
	wslSvc, err := NewService(Options{
		Host:   workspace.Host{Kind: workspace.HostWSL, ID: "Ubuntu", Distro: "Ubuntu"},
		Runner: stubRunner,
	})
	if err != nil {
		t.Fatalf("NewService(WSL): %v", err)
	}

	for _, svc := range []*Service{localSvc, wslSvc} {
		for _, badRoot := range wslPaths {
			if _, err := svc.Status(ctx, badRoot); !errors.Is(err, ErrWSLDirectScanForbidden) {
				t.Fatalf("Status(%q) on %s err = %v, want ErrWSLDirectScanForbidden", badRoot, svc.Host().Kind, err)
			}
			if _, err := svc.DiffWorktree(ctx, badRoot); !errors.Is(err, ErrWSLDirectScanForbidden) {
				t.Fatalf("DiffWorktree(%q) on %s err = %v, want ErrWSLDirectScanForbidden", badRoot, svc.Host().Kind, err)
			}
			if _, err := svc.DiffMergeBase(ctx, badRoot, "main"); !errors.Is(err, ErrWSLDirectScanForbidden) {
				t.Fatalf("DiffMergeBase(%q) on %s err = %v, want ErrWSLDirectScanForbidden", badRoot, svc.Host().Kind, err)
			}
			if _, err := svc.ShowBlob(ctx, badRoot, "HEAD:a.go"); !errors.Is(err, ErrWSLDirectScanForbidden) {
				t.Fatalf("ShowBlob(%q) on %s err = %v, want ErrWSLDirectScanForbidden", badRoot, svc.Host().Kind, err)
			}
		}
	}
	if len(calls) != 0 {
		t.Fatalf("runner invoked %d times for rejected WSL UNC paths, want 0", len(calls))
	}

	if _, err := wslSvc.Status(ctx, `C:\src\repo`); !errors.Is(err, workspace.ErrForeignPath) {
		t.Fatalf("WSL Status(C:\\src\\repo) err = %v, want ErrForeignPath", err)
	}

	var recorded []ExecRequest
	delegatingRunner := RunnerExecutorFunc(func(_ context.Context, req ExecRequest) (ExecResult, error) {
		recorded = append(recorded, req)
		if len(req.Argv) < 2 || req.Argv[0] != "git" {
			return ExecResult{}, fmt.Errorf("unexpected argv[0]: %v", req.Argv)
		}
		if slices.Contains(req.Argv, "-c") && slices.Contains(req.Argv, "/bin/sh") {
			return ExecResult{}, fmt.Errorf("shell invocation forbidden: %v", req.Argv)
		}
		joined := strings.Join(req.Argv, " ")
		switch {
		case strings.Contains(joined, "rev-parse --show-toplevel"):
			return ExecResult{Stdout: []byte("/home/alice/project\n")}, nil
		case strings.Contains(joined, "status --porcelain=v1 -b -z"):
			return ExecResult{
				Stdout: []byte("## feat...origin/feat [ahead 2, behind 1]\x00M  main.go\x00?? extra.txt\x00"),
			}, nil
		case strings.Contains(joined, "status --porcelain=v1 -z"):
			return ExecResult{Stdout: []byte("M  main.go\x00?? extra.txt\x00")}, nil
		case strings.Contains(joined, "rev-parse --verify HEAD"):
			return ExecResult{Stdout: []byte("abc123\n")}, nil
		case strings.Contains(joined, "merge-base HEAD main"):
			return ExecResult{Stdout: []byte("deadbeef\n")}, nil
		case strings.Contains(joined, "diff -M --numstat -z"):
			return ExecResult{Stdout: []byte("1\t1\tmain.go\x00")}, nil
		case strings.Contains(joined, "diff --no-index"):
			return ExecResult{
				ExitCode: 1,
				Stdout: []byte(
					"diff --git a/dev/null b/extra.txt\nnew file mode 100644\n" +
						"--- /dev/null\n+++ b/extra.txt\n@@ -0,0 +1,1 @@\n+from-wsl\n",
				),
			}, nil
		case strings.Contains(joined, "diff -M --no-color"):
			return ExecResult{
				Stdout: []byte(
					"diff --git a/main.go b/main.go\n--- a/main.go\n+++ b/main.go\n" +
						"@@ -1,1 +1,1 @@\n-old\n+new\n",
				),
			}, nil
		case strings.Contains(joined, "cat-file blob HEAD:main.go"):
			return ExecResult{Stdout: []byte("old\n")}, nil
		default:
			return ExecResult{}, fmt.Errorf("unexpected git command: %v", req.Argv)
		}
	})

	wslExecSvc, err := NewService(Options{
		Host:   workspace.Host{Kind: workspace.HostWSL, ID: "Ubuntu", Distro: "Ubuntu"},
		Runner: delegatingRunner,
	})
	if err != nil {
		t.Fatalf("NewService(delegating): %v", err)
	}

	linuxRoot := "/home/alice/project"
	st, err := wslExecSvc.Status(ctx, linuxRoot)
	if err != nil {
		t.Fatalf("WSL Status: %v", err)
	}
	if st.Branch != "feat" || st.Upstream != "origin/feat" || st.Ahead != 2 || st.Behind != 1 || len(st.Entries) != 2 {
		t.Fatalf("unexpected WSL Status: %+v", st)
	}

	wtDiffs, err := wslExecSvc.DiffWorktree(ctx, linuxRoot)
	if err != nil {
		t.Fatalf("WSL DiffWorktree: %v", err)
	}
	if len(wtDiffs) != 2 {
		t.Fatalf("WSL DiffWorktree len = %d, want 2 (%+v)", len(wtDiffs), wtDiffs)
	}
	if extra, ok := findDiffByPath(wtDiffs, "extra.txt"); !ok || extra.Additions != 1 {
		t.Fatalf("WSL untracked extra.txt = %+v (ok=%v)", extra, ok)
	}

	mbDiffs, err := wslExecSvc.DiffMergeBase(ctx, linuxRoot, "main")
	if err != nil {
		t.Fatalf("WSL DiffMergeBase: %v", err)
	}
	if len(mbDiffs) != 2 {
		t.Fatalf("WSL DiffMergeBase len = %d, want 2", len(mbDiffs))
	}

	blob, err := wslExecSvc.ShowBlob(ctx, linuxRoot, "HEAD:main.go")
	if err != nil {
		t.Fatalf("WSL ShowBlob: %v", err)
	}
	if string(blob) != "old\n" {
		t.Fatalf("WSL ShowBlob = %q, want old\\n", string(blob))
	}

	for _, req := range recorded {
		if req.Host.Kind != workspace.HostWSL || req.Host.Distro != "Ubuntu" || req.Root != linuxRoot {
			t.Fatalf("delegated request had wrong host/root: %+v", req)
		}
		if !slices.Contains(req.Env, "GIT_OPTIONAL_LOCKS=0") {
			t.Fatalf("delegated request missing GIT_OPTIONAL_LOCKS=0: %+v", req.Env)
		}
	}
}

func TestFlagInjectionAndPathValidationGuards(t *testing.T) {
	ctx := context.Background()
	svc := NewLocalService()
	root := t.TempDir()

	for _, badRef := range []string{"", " ", "--all", "-n", "main --all", "main\x00evil", "bad\nref"} {
		if _, err := svc.DiffMergeBase(ctx, root, badRef); !errors.Is(err, ErrInvalidRef) {
			t.Fatalf("DiffMergeBase(%q) err = %v, want ErrInvalidRef", badRef, err)
		}
	}

	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := svc.Status(canceledCtx, root); !errors.Is(err, context.Canceled) {
		t.Fatalf("Status(canceled) err = %v, want context.Canceled", err)
	}

	for _, badSpec := range []string{
		"",
		"-p",
		"--stat",
		"HEAD",
		":file.go",
		"HEAD:",
		"-HEAD:file.go",
		"HEAD:../escape.go",
		"HEAD:/etc/passwd",
		`HEAD:C:\windows\win.ini`,
	} {
		_, err := svc.ShowBlob(ctx, root, badSpec)
		if !errors.Is(err, ErrInvalidRef) && !errors.Is(err, ErrInvalidPath) {
			t.Fatalf("ShowBlob(%q) err = %v, want ErrInvalidRef or ErrInvalidPath", badSpec, err)
		}
	}
}

func TestParseUnifiedDiffHunkEdgeCases(t *testing.T) {
	raw := strings.Join([]string{
		`diff --git "a/dir with spaces/old.md" "b/dir with spaces/new.md"`,
		`similarity index 80%`,
		`rename from "dir with spaces/old.md"`,
		`rename to "dir with spaces/new.md"`,
		`--- "a/dir with spaces/old.md"`,
		`+++ "b/dir with spaces/new.md"`,
		`@@ -1,3 +1,3 @@`,
		` title`,
		`---- separator`,
		`++++ separator`,
		` footer`,
		``,
	}, "\n")

	diffs := ParseUnifiedDiff(raw, DefaultSizeLimits())
	if len(diffs) != 1 {
		t.Fatalf("parsed %d diffs, want 1", len(diffs))
	}
	d := diffs[0]
	if d.Path != "dir with spaces/new.md" || d.OrigPath != "dir with spaces/old.md" {
		t.Fatalf("paths = (%q, %q)", d.OrigPath, d.Path)
	}
	if d.Additions != 1 || d.Deletions != 1 {
		t.Fatalf("counts = +%d -%d, want +1 -1 (must count literal ---/+++ lines in hunk)", d.Additions, d.Deletions)
	}
}

func TestWorktreeInspectBranchesCloneAndInit(t *testing.T) {
	ctx := context.Background()
	svc := NewLocalService()

	plainDir := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(plainDir))
	insp, err := svc.InspectRepo(ctx, plainDir)
	if err != nil {
		t.Fatalf("InspectRepo(plain): %v", err)
	}
	if insp.IsGit {
		t.Fatalf("expected non-git dir, got %+v", insp)
	}

	initDir := filepath.Join(t.TempDir(), "fresh")
	if err := os.MkdirAll(initDir, 0o755); err != nil {
		t.Fatalf("mkdir initDir: %v", err)
	}
	if err := svc.Init(ctx, initDir, "main"); err != nil {
		t.Fatalf("Init: %v", err)
	}
	insp, err = svc.InspectRepo(ctx, initDir)
	if err != nil || !insp.IsGit || insp.Branch != "main" {
		t.Fatalf("InspectRepo(unborn) = (%+v, %v), want git on main", insp, err)
	}

	root := initTestRepo(t)
	writeFixtureFile(t, root, "README.md", []byte("hello\n"))
	runGitFixture(t, root, "add", ".")
	runGitFixture(t, root, "commit", "-m", "initial")

	wtDir := filepath.Join(t.TempDir(), "feat-wt")
	wt, err := svc.AddWorktree(ctx, root, AddWorktreeOptions{
		Path:         wtDir,
		Branch:       "feat/worktree",
		BaseRef:      "main",
		CreateBranch: true,
	})
	if err != nil {
		t.Fatalf("AddWorktree: %v", err)
	}
	if wt.Branch != "feat/worktree" {
		t.Fatalf("AddWorktree branch = %q, want feat/worktree", wt.Branch)
	}

	branches, err := svc.ListBranches(ctx, root)
	if err != nil {
		t.Fatalf("ListBranches: %v", err)
	}
	if branches.DefaultBranch != "main" || !slices.Contains(branches.Branches, "feat/worktree") {
		t.Fatalf("ListBranches = %+v", branches)
	}

	wts, err := svc.ListWorktrees(ctx, root)
	if err != nil || len(wts) != 2 || !wts[0].IsMain || wts[1].IsMain {
		t.Fatalf("ListWorktrees = (%+v, %v), want 2 worktrees with first main", wts, err)
	}

	if err := svc.RemoveWorktree(ctx, root, wtDir, false); err != nil {
		t.Fatalf("RemoveWorktree: %v", err)
	}
	wtsAfter, err := svc.ListWorktrees(ctx, root)
	if err != nil || len(wtsAfter) != 1 {
		t.Fatalf("ListWorktrees after remove = (%+v, %v), want 1", wtsAfter, err)
	}

	cloneParent := t.TempDir()
	cloneTarget := filepath.Join(cloneParent, "cloned")
	cloned, err := svc.Clone(ctx, cloneParent, root, cloneTarget)
	if err != nil || cloned == "" {
		t.Fatalf("Clone = (%q, %v)", cloned, err)
	}
	if _, err := svc.Clone(ctx, cloneParent, "--upload-pack=evil", filepath.Join(cloneParent, "bad")); !errors.Is(err, ErrInvalidRef) {
		t.Fatalf("Clone flag injection err = %v, want ErrInvalidRef", err)
	}
}

func TestSubdirectoryStatusDiffExcludesFallbackAndUntracked(t *testing.T) {
	ctx := context.Background()
	root := initTestRepo(t)
	svc := NewLocalService()

	writeFixtureFile(t, root, "README.md", []byte("top v1\n"))
	writeFixtureFile(t, root, "old_top.go", []byte("package top\nfunc A() {}\n"))
	writeFixtureFile(t, root, "nested/sub/in_sub.go", []byte("package sub\nfunc B() {}\n"))
	writeFixtureFile(t, root, "asset.bin", []byte{0x89, 0x50, 0x4E, 0x47, 0x00, 0x01})
	writeFixtureFile(t, root, "tracked_huge.txt", []byte("seed\n"))
	runGitFixture(t, root, "add", ".")
	runGitFixture(t, root, "commit", "-m", "initial")

	runGitFixture(t, root, "checkout", "-b", "feat/sub")
	writeFixtureFile(t, root, "README.md", []byte("top v1\ntop v2\n"))
	runGitFixture(t, root, "mv", "old_top.go", "new_top.go")
	writeFixtureFile(t, root, "nested/sub/in_sub.go", []byte("package sub\nfunc B() int { return 2 }\n"))
	writeFixtureFile(t, root, "asset.bin", []byte{0x89, 0x50, 0x4E, 0x47, 0x00, 0x09, 0x0A})
	writeFixtureFile(t, root, "untracked_top.txt", []byte("u1\nu2\n"))
	writeFixtureFile(t, root, "nested/sub/untracked_sub.txt", []byte("sub-u\n"))

	subDir := filepath.Join(root, "nested", "sub")

	resolvedRoot, err := svc.ResolveRepoRoot(ctx, subDir)
	if err != nil {
		t.Fatalf("ResolveRepoRoot(subDir): %v", err)
	}
	wantEval, _ := filepath.EvalSymlinks(root)
	gotEval, _ := filepath.EvalSymlinks(resolvedRoot)
	if wantEval == "" {
		wantEval = filepath.Clean(root)
	}
	if gotEval == "" {
		gotEval = filepath.Clean(resolvedRoot)
	}
	if !strings.EqualFold(gotEval, wantEval) {
		t.Fatalf("ResolveRepoRoot(subDir) = %q, want %q", resolvedRoot, root)
	}

	st, err := svc.Status(ctx, subDir)
	if err != nil {
		t.Fatalf("Status(subDir): %v", err)
	}
	if st.Branch != "feat/sub" {
		t.Fatalf("Status(subDir) branch = %q, want feat/sub", st.Branch)
	}
	var sawTopUntracked, sawTopMod bool
	for _, e := range st.Entries {
		if e.Path == "untracked_top.txt" && e.Index == '?' && e.Worktree == '?' {
			sawTopUntracked = true
		}
		if e.Path == "README.md" {
			sawTopMod = true
		}
	}
	if !sawTopUntracked || !sawTopMod {
		t.Fatalf("Status(subDir) missing top-level entries: %+v", st.Entries)
	}

	diffs, err := svc.DiffWorktree(ctx, subDir)
	if err != nil {
		t.Fatalf("DiffWorktree(subDir): %v", err)
	}
	if d, ok := findDiffByPath(diffs, "README.md"); !ok || !strings.Contains(d.Patch, "+top v2") {
		t.Fatalf("README.md diff from subdir = %+v (ok=%v)", d, ok)
	}
	if d, ok := findDiffByPath(diffs, "new_top.go"); !ok || d.OrigPath != "old_top.go" {
		t.Fatalf("new_top.go rename diff from subdir = %+v (ok=%v)", d, ok)
	}
	if d, ok := findDiffByPath(diffs, "nested/sub/in_sub.go"); !ok || !strings.Contains(d.Patch, "return 2") {
		t.Fatalf("nested/sub/in_sub.go diff from subdir = %+v (ok=%v)", d, ok)
	}
	if d, ok := findDiffByPath(diffs, "asset.bin"); !ok || !d.Binary || d.Patch != "" {
		t.Fatalf("asset.bin diff from subdir = %+v (ok=%v)", d, ok)
	}
	if d, ok := findDiffByPath(diffs, "untracked_top.txt"); !ok || d.Additions != 2 || !strings.Contains(d.Patch, "+u1") {
		t.Fatalf("untracked_top.txt diff from subdir = %+v (ok=%v)", d, ok)
	}
	if d, ok := findDiffByPath(diffs, "nested/sub/untracked_sub.txt"); !ok || d.Additions != 1 || !strings.Contains(d.Patch, "+sub-u") {
		t.Fatalf("nested/sub/untracked_sub.txt diff from subdir = %+v (ok=%v)", d, ok)
	}

	writeFixtureFile(t, root, "tracked_huge.txt", bytes.Repeat([]byte("0123456789abcdefghij\n"), 300))
	tightSvc, err := NewService(Options{
		Host: workspace.Host{Kind: workspace.HostLocal, ID: "local"},
		Limits: SizeLimits{
			MaxDiffBytes:            4096,
			MaxReasonableDiffBytes:  2048,
			MaxCharsPerLine:         120,
			DiffLineRenderLimit:     50,
			DeletionLineRenderLimit: 40,
			AutoCollapseLines:       10,
			ContextLines:            3,
		},
	})
	if err != nil {
		t.Fatalf("NewService(tight): %v", err)
	}
	tightDiffs, err := tightSvc.DiffWorktree(ctx, subDir)
	if err != nil {
		t.Fatalf("tight DiffWorktree(subDir): %v", err)
	}
	if d, ok := findDiffByPath(tightDiffs, "README.md"); !ok || d.Truncated || !strings.Contains(d.Patch, "+top v2") {
		t.Fatalf("fallback per-file README.md diff from subdir = %+v (ok=%v)", d, ok)
	}
	if d, ok := findDiffByPath(tightDiffs, "tracked_huge.txt"); !ok || !d.Truncated {
		t.Fatalf("fallback per-file tracked_huge.txt from subdir = %+v (ok=%v)", d, ok)
	}

	mbDiffs, err := svc.DiffMergeBase(ctx, subDir, "main")
	if err != nil {
		t.Fatalf("DiffMergeBase(subDir): %v", err)
	}
	if d, ok := findDiffByPath(mbDiffs, "untracked_top.txt"); !ok || d.Additions != 2 {
		t.Fatalf("DiffMergeBase(subDir) untracked_top.txt = %+v (ok=%v)", d, ok)
	}
	blob, err := svc.ShowBlob(ctx, subDir, "HEAD:README.md")
	if err != nil || string(blob) != "top v1\n" {
		t.Fatalf("ShowBlob(subDir) = (%q, %v), want top v1\\n", string(blob), err)
	}
}

func TestWSLSubdirectoryDelegationResolvesTopLevelAndTopPathspecs(t *testing.T) {
	ctx := context.Background()
	subDir := "/home/alice/project/apps/web"
	topDir := "/home/alice/project"

	var recorded []ExecRequest
	runner := RunnerExecutorFunc(func(_ context.Context, req ExecRequest) (ExecResult, error) {
		recorded = append(recorded, req)
		joined := strings.Join(req.Argv, " ")
		switch {
		case strings.Contains(joined, "rev-parse --show-toplevel"):
			return ExecResult{Stdout: []byte(topDir + "\n")}, nil
		case strings.Contains(joined, "status --porcelain=v1 -z"):
			return ExecResult{Stdout: []byte("M  README.md\x00M  bin.dat\x00?? docs/new.md\x00")}, nil
		case strings.Contains(joined, "diff -M --numstat -z"):
			return ExecResult{Stdout: []byte("1\t0\tREADME.md\x00-\t-\tbin.dat\x00")}, nil
		case strings.Contains(joined, "diff --no-index"):
			return ExecResult{
				ExitCode: 1,
				Stdout: []byte(
					"diff --git a/dev/null b/docs/new.md\nnew file mode 100644\n" +
						"--- /dev/null\n+++ b/docs/new.md\n@@ -0,0 +1,1 @@\n+hello\n",
				),
			}, nil
		case strings.Contains(joined, "diff -M --no-color"):
			return ExecResult{
				Stdout: []byte(
					"diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n" +
						"@@ -1,1 +1,2 @@\n init\n+added\n",
				),
			}, nil
		default:
			return ExecResult{}, fmt.Errorf("unexpected git command: %v", req.Argv)
		}
	})

	svc, err := NewService(Options{
		Host:   workspace.Host{Kind: workspace.HostWSL, ID: "Ubuntu", Distro: "Ubuntu"},
		Runner: runner,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	diffs, err := svc.DiffWorktree(ctx, subDir)
	if err != nil {
		t.Fatalf("DiffWorktree(WSL subdir): %v", err)
	}
	if d, ok := findDiffByPath(diffs, "docs/new.md"); !ok || d.Additions != 1 {
		t.Fatalf("WSL subdir untracked docs/new.md = %+v (ok=%v)", d, ok)
	}
	if d, ok := findDiffByPath(diffs, "bin.dat"); !ok || !d.Binary {
		t.Fatalf("WSL subdir bin.dat = %+v (ok=%v)", d, ok)
	}

	var sawTopExclude bool
	for _, req := range recorded {
		joined := strings.Join(req.Argv, " ")
		if strings.Contains(joined, "rev-parse --show-toplevel") {
			if req.Root != subDir {
				t.Fatalf("rev-parse root = %q, want %q", req.Root, subDir)
			}
			continue
		}
		if req.Root != topDir {
			t.Fatalf("post-resolve git cmd %v ran with root %q, want %q", req.Argv, req.Root, topDir)
		}
		if slices.Contains(req.Argv, ":(top)") && slices.Contains(req.Argv, ":(top,exclude,literal)bin.dat") {
			sawTopExclude = true
		}
	}
	if !sawTopExclude {
		t.Fatalf("expected :(top) and :(top,exclude,literal)bin.dat in recorded requests: %+v", recorded)
	}
}

func sumFileDiffStats(diffs []workspace.FileDiff) WorktreeDiffStats {
	out := WorktreeDiffStats{Files: len(diffs)}
	for _, d := range diffs {
		out.Additions += d.Additions
		out.Deletions += d.Deletions
	}
	return out
}

func TestDiffWorktreeStatsAndMergeBaseStatsMatchFullDiffs(t *testing.T) {
	ctx := context.Background()
	root := initTestRepo(t)
	svc := NewLocalService()

	writeFixtureFile(t, root, "unborn_staged.txt", []byte("one\ntwo\n"))
	runGitFixture(t, root, "add", "unborn_staged.txt")
	writeFixtureFile(t, root, "unborn_untracked.txt", []byte("no trailing newline"))

	unbornStatus, err := svc.Status(ctx, root)
	if err != nil {
		t.Fatalf("unborn Status: %v", err)
	}
	unbornStats, err := svc.DiffWorktreeStats(ctx, root, unbornStatus)
	if err != nil {
		t.Fatalf("unborn DiffWorktreeStats: %v", err)
	}
	unbornFull, err := svc.DiffWorktree(ctx, root)
	if err != nil {
		t.Fatalf("unborn DiffWorktree: %v", err)
	}
	if want := sumFileDiffStats(unbornFull); unbornStats != want {
		t.Fatalf("unborn stats = %+v, want %+v", unbornStats, want)
	}

	writeFixtureFile(t, root, "sub/base.txt", []byte("a\nb\nc\n"))
	writeFixtureFile(t, root, "bin.dat", []byte{0x00, 0x01, 0x02})
	runGitFixture(t, root, "add", ".")
	runGitFixture(t, root, "commit", "-m", "init")

	cleanStatus, err := svc.Status(ctx, root)
	if err != nil {
		t.Fatalf("clean Status: %v", err)
	}
	cleanStats, err := svc.DiffWorktreeStats(ctx, root, cleanStatus)
	if err != nil {
		t.Fatalf("clean DiffWorktreeStats: %v", err)
	}
	if cleanStats != (WorktreeDiffStats{}) {
		t.Fatalf("clean stats = %+v, want zero", cleanStats)
	}

	runGitFixture(t, root, "checkout", "-b", "feature")
	writeFixtureFile(t, root, "sub/base.txt", []byte("a\nb2\nc\nd\n"))
	runGitFixture(t, root, "add", "sub/base.txt")
	runGitFixture(t, root, "commit", "-m", "feature commit")

	mbStatus, err := svc.Status(ctx, root)
	if err != nil {
		t.Fatalf("merge-base Status: %v", err)
	}
	mbStats, err := svc.DiffMergeBaseStats(ctx, filepath.Join(root, "sub"), "main", mbStatus)
	if err != nil {
		t.Fatalf("DiffMergeBaseStats: %v", err)
	}
	mbFull, err := svc.DiffMergeBase(ctx, filepath.Join(root, "sub"), "main")
	if err != nil {
		t.Fatalf("DiffMergeBase: %v", err)
	}
	if want := sumFileDiffStats(mbFull); mbStats != want {
		t.Fatalf("merge-base stats = %+v, want %+v", mbStats, want)
	}

	writeFixtureFile(t, root, "sub/base.txt", []byte("a\nb2\ne\nf\ng\n"))
	writeFixtureFile(t, root, "bin.dat", []byte{0x00, 0x09, 0x0A})
	writeFixtureFile(t, root, "new_text.txt", []byte("x\ny"))
	writeFixtureFile(t, root, "new_empty.txt", []byte{})
	writeFixtureFile(t, root, "new_bin.dat", []byte{0x01, 0x00, 0x02})

	subDir := filepath.Join(root, "sub")
	dirtyStatus, err := svc.Status(ctx, subDir)
	if err != nil {
		t.Fatalf("dirty Status: %v", err)
	}
	wtStats, err := svc.DiffWorktreeStats(ctx, subDir, dirtyStatus)
	if err != nil {
		t.Fatalf("DiffWorktreeStats(subDir): %v", err)
	}
	wtFull, err := svc.DiffWorktree(ctx, subDir)
	if err != nil {
		t.Fatalf("DiffWorktree(subDir): %v", err)
	}
	if want := sumFileDiffStats(wtFull); wtStats != want {
		t.Fatalf("worktree stats = %+v, want %+v", wtStats, want)
	}
}

func TestWSLDiffWorktreeStatsAvoidsUnifiedPatchCommand(t *testing.T) {
	ctx := context.Background()
	topDir := "/home/alice/project"
	var sawPatchCmd bool
	runner := RunnerExecutorFunc(func(_ context.Context, req ExecRequest) (ExecResult, error) {
		joined := strings.Join(req.Argv, " ")
		switch {
		case strings.Contains(joined, "rev-parse --show-toplevel"):
			return ExecResult{Stdout: []byte(topDir + "\n")}, nil
		case strings.Contains(joined, "diff -M --numstat -z"):
			return ExecResult{Stdout: []byte("4\t1\tREADME.md\x00-\t-\tbin.dat\x00")}, nil
		case strings.Contains(joined, "diff --no-index --numstat -z"):
			return ExecResult{
				ExitCode: 1,
				Stdout:   []byte("3\t0\t\x00/dev/null\x00docs/new.md\x00"),
			}, nil
		case strings.Contains(joined, "diff -M --no-color"):
			sawPatchCmd = true
			return ExecResult{}, fmt.Errorf("unexpected full unified diff: %v", req.Argv)
		default:
			return ExecResult{}, fmt.Errorf("unexpected git command: %v", req.Argv)
		}
	})

	svc, err := NewService(Options{
		Host:   workspace.Host{Kind: workspace.HostWSL, ID: "Ubuntu", Distro: "Ubuntu"},
		Runner: runner,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	status := workspace.RepoStatus{
		Branch: "main",
		Entries: []workspace.StatusEntry{
			{Path: "README.md", Worktree: 'M'},
			{Path: "bin.dat", Worktree: 'M'},
			{Path: "docs/new.md", Index: '?', Worktree: '?'},
		},
	}
	got, err := svc.DiffWorktreeStats(ctx, topDir+"/apps/web", status)
	if err != nil {
		t.Fatalf("DiffWorktreeStats(WSL): %v", err)
	}
	if sawPatchCmd {
		t.Fatal("DiffWorktreeStats must not invoke unified diff")
	}
	want := WorktreeDiffStats{Files: 3, Additions: 7, Deletions: 1}
	if got != want {
		t.Fatalf("WSL stats = %+v, want %+v", got, want)
	}
}

func TestResolveRepoRootCacheAvoidsDuplicateSubprocessAndInvalidatesOnMissingGit(t *testing.T) {
	ctx := context.Background()
	topDir := "/home/alice/cached-repo"
	subDir := topDir + "/pkg/sub"
	revParseCalls := 0
	runner := RunnerExecutorFunc(func(_ context.Context, req ExecRequest) (ExecResult, error) {
		joined := strings.Join(req.Argv, " ")
		switch {
		case strings.Contains(joined, "rev-parse --show-toplevel"):
			revParseCalls++
			return ExecResult{Stdout: []byte(topDir + "\n")}, nil
		case strings.Contains(joined, "status --porcelain=v1 -b -z"):
			return ExecResult{Stdout: []byte("## main\x00 M a.go\x00")}, nil
		case strings.Contains(joined, "diff -M --numstat -z"):
			return ExecResult{Stdout: []byte("2\t1\ta.go\x00")}, nil
		default:
			return ExecResult{}, fmt.Errorf("unexpected git command: %v", req.Argv)
		}
	})

	wslSvc, err := NewService(Options{
		Host:   workspace.Host{Kind: workspace.HostWSL, ID: "Ubuntu", Distro: "Ubuntu"},
		Runner: runner,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	st, err := wslSvc.Status(ctx, subDir)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if _, err := wslSvc.ResolveRepoRoot(ctx, subDir); err != nil {
		t.Fatalf("ResolveRepoRoot: %v", err)
	}
	if _, err := wslSvc.DiffWorktreeStats(ctx, subDir, st); err != nil {
		t.Fatalf("DiffWorktreeStats: %v", err)
	}
	if revParseCalls != 1 {
		t.Fatalf("rev-parse --show-toplevel invoked %d times, want 1", revParseCalls)
	}

	localRoot := initTestRepo(t)
	localSvc := NewLocalService()
	resolved, err := localSvc.ResolveRepoRoot(ctx, localRoot)
	if err != nil || resolved == "" {
		t.Fatalf("local ResolveRepoRoot = (%q, %v)", resolved, err)
	}
	if err := os.RemoveAll(filepath.Join(localRoot, ".git")); err != nil {
		t.Fatalf("remove .git: %v", err)
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(localRoot))
	if _, err := localSvc.ResolveRepoRoot(ctx, localRoot); err == nil {
		t.Fatal("expected ResolveRepoRoot to invalidate cached entry after .git removal")
	}
}
