package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func initDaemonGitFixture(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.email", "test@neowarp.dev"},
		{"config", "user.name", "NeoWarp Test"},
		{"config", "commit.gpgsign", "false"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("git %s: %v (%s)", strings.Join(args, " "), err, stderr.String())
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write main.go: %v", err)
	}
	for _, args := range [][]string{{"add", "."}, {"commit", "-m", "init"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("git %s: %v (%s)", strings.Join(args, " "), err, stderr.String())
		}
	}
}

func TestProjectsRPCMainPathAndFailureGuards(t *testing.T) {
	ctx, d := newWiringTestDaemon(t)
	cli := attachTestIPCClient(t, ctx, d, nil)

	tmpRoot := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", tmpRoot)
	repoDir := filepath.Join(tmpRoot, "WarpCore")
	initDaemonGitFixture(t, repoDir)
	plainDir := filepath.Join(tmpRoot, "NotesFolder")
	if err := os.MkdirAll(plainDir, 0o755); err != nil {
		t.Fatalf("mkdir plainDir: %v", err)
	}

	var envList rpcv1.EnvListResult
	if err := cli.Call(ctx, rpcv1.MethodEnvList, nil, &envList); err != nil {
		t.Fatalf("env.list: %v", err)
	}
	if len(envList.Environments) == 0 || envList.Environments[0].ID != "local" {
		t.Fatalf("env.list missing local env: %+v", envList.Environments)
	}

	var browse rpcv1.EnvBrowseDirResult
	if err := cli.Call(ctx, rpcv1.MethodEnvBrowseDir, rpcv1.EnvBrowseDirParams{
		EnvID: "local",
		Path:  tmpRoot,
	}, &browse); err != nil {
		t.Fatalf("env.browseDir: %v", err)
	}
	if len(browse.Entries) < 2 {
		t.Fatalf("env.browseDir entries = %+v, want >= 2", browse.Entries)
	}

	var sshEnv rpcv1.Environment
	if err := cli.Call(ctx, rpcv1.MethodEnvSSHUpsert, rpcv1.EnvSSHUpsertParams{
		Label: "gpu-box",
		SSHConfig: rpcv1.SSHConfig{
			Host: "10.0.0.8",
			User: "dev",
			Port: 22,
		},
	}, &sshEnv); err != nil {
		t.Fatalf("env.ssh.upsert: %v", err)
	}
	if sshEnv.ID != "ssh:gpu-box" || sshEnv.Kind != "ssh" {
		t.Fatalf("sshEnv = %+v", sshEnv)
	}

	var insp rpcv1.ProjectInspectResult
	if err := cli.Call(ctx, rpcv1.MethodProjectInspect, rpcv1.ProjectInspectParams{
		Path: repoDir,
	}, &insp); err != nil {
		t.Fatalf("project.inspect: %v", err)
	}
	if !insp.IsGit || insp.Branch != "main" {
		t.Fatalf("project.inspect = %+v", insp)
	}

	var addedGit rpcv1.ProjectAddResult
	if err := cli.Call(ctx, rpcv1.MethodProjectAdd, rpcv1.ProjectAddParams{
		Mode: "existing",
		Path: repoDir,
	}, &addedGit); err != nil {
		t.Fatalf("project.add(git): %v", err)
	}
	var addedFolder rpcv1.ProjectAddResult
	if err := cli.Call(ctx, rpcv1.MethodProjectAdd, rpcv1.ProjectAddParams{
		Mode: "existing",
		Path: plainDir,
	}, &addedFolder); err != nil {
		t.Fatalf("project.add(folder): %v", err)
	}

	var wt rpcv1.Workspace
	if err := cli.Call(ctx, rpcv1.MethodWorkspaceCreate, rpcv1.WorkspaceCreateParams{
		ProjectID: addedGit.Project.ID,
		Mode:      "new_worktree",
		Name:      "rpc-wt",
		BaseRef:   "main",
	}, &wt); err != nil {
		t.Fatalf("workspace.create: %v", err)
	}

	var branches rpcv1.WorkspaceBranchesResult
	if err := cli.Call(ctx, rpcv1.MethodWorkspaceBranches, rpcv1.WorkspaceBranchesParams{
		ProjectID: addedGit.Project.ID,
	}, &branches); err != nil {
		t.Fatalf("workspace.branches: %v", err)
	}
	if branches.DefaultBranch != "main" || len(branches.Branches) < 2 {
		t.Fatalf("workspace.branches = %+v", branches)
	}

	var cat rpcv1.CatalogSnapshot
	if err := cli.Call(ctx, rpcv1.MethodProjectCatalog, nil, &cat); err != nil {
		t.Fatalf("project.catalog: %v", err)
	}
	if len(cat.Projects) != 2 || len(cat.Workspaces) != 3 {
		t.Fatalf("project.catalog counts = (p=%d ws=%d), want (2, 3)", len(cat.Projects), len(cat.Workspaces))
	}

	pinned := true
	var updatedWS rpcv1.Workspace
	if err := cli.Call(ctx, rpcv1.MethodWorkspaceUpdate, rpcv1.WorkspaceUpdateParams{
		WorkspaceID: wt.ID,
		Pinned:      &pinned,
	}, &updatedWS); err != nil || !updatedWS.Pinned {
		t.Fatalf("workspace.update = (%+v, %v)", updatedWS, err)
	}

	if err := cli.Call(ctx, rpcv1.MethodWorkspaceRemove, rpcv1.WorkspaceRemoveParams{
		WorkspaceID:    wt.ID,
		RemoveWorktree: true,
	}, nil); err != nil {
		t.Fatalf("workspace.remove: %v", err)
	}

	err := cli.Call(ctx, rpcv1.MethodProjectAdd, rpcv1.ProjectAddParams{
		Mode: "existing",
		Path: repoDir,
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeOperationConflict)

	err = cli.Call(ctx, rpcv1.MethodProjectAdd, rpcv1.ProjectAddParams{
		Mode: "existing",
		Path: filepath.Join(tmpRoot, "does-not-exist"),
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeNotFound)

	err = cli.Call(ctx, rpcv1.MethodEnvSSHUpsert, rpcv1.EnvSSHUpsertParams{
		Label: "bad-ssh",
		SSHConfig: rpcv1.SSHConfig{
			Host:       "10.0.0.9",
			SSHOptions: []string{"ProxyCommand=evil"},
		},
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)

	err = cli.Call(ctx, rpcv1.MethodWorkspaceCreate, rpcv1.WorkspaceCreateParams{
		ProjectID: addedFolder.Project.ID,
		Mode:      "new_worktree",
		Name:      "bad-wt",
	}, nil)
	assertRPCErrorCode(t, err, rpcv1.CodeInvalidParams)

	if err := cli.Call(ctx, rpcv1.MethodEnvSSHDelete, rpcv1.EnvSSHDeleteParams{EnvID: sshEnv.ID}, nil); err != nil {
		t.Fatalf("env.ssh.delete: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodProjectRemove, rpcv1.ProjectRemoveParams{ProjectID: addedGit.Project.ID}, nil); err != nil {
		t.Fatalf("project.remove: %v", err)
	}
	if _, err := os.Stat(repoDir); err != nil {
		t.Fatalf("project.remove must not delete repo on disk: %v", err)
	}
}
