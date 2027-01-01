package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/bots"
	"github.com/Rycen7822/NeoWarp/core/bots/control"
	"github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/acp"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/core/controlspec"
	"github.com/Rycen7822/NeoWarp/core/feeds"
	"github.com/Rycen7822/NeoWarp/core/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/redact"
	"github.com/Rycen7822/NeoWarp/platform/store"
	"github.com/Rycen7822/NeoWarp/platform/store/migrations"
	"github.com/Rycen7822/NeoWarp/platform/sxs"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func TestCheckFlagSelfCheck(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"--check", "--data-dir", dir}, bytes.NewReader(nil), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("runCLI --check returned %d (stderr=%s)", code, stderr.String())
	}
	var rep CheckReport
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatalf("decode check report %q: %v", stdout.String(), err)
	}
	if !rep.OK || rep.EndpointAddr == "" || rep.SecurityACL == "" || rep.SchemaVersion != migrations.LatestVersion {
		t.Fatalf("unexpected check report: %+v", rep)
	}
}

func TestCheckHonorsEnvDataDirWithoutMkdir(t *testing.T) {
	nonExistent := filepath.Join(t.TempDir(), "should-not-be-created")
	t.Setenv("NEOWARP_ADE_DATA_DIR", nonExistent)

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"--check"}, bytes.NewReader(nil), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("runCLI --check returned %d (stderr=%s)", code, stderr.String())
	}
	var rep CheckReport
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatalf("decode check report: %v", err)
	}
	if rep.DataDir != nonExistent {
		t.Fatalf("DataDir = %q, want %q from NEOWARP_ADE_DATA_DIR", rep.DataDir, nonExistent)
	}
	if _, err := os.Stat(nonExistent); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("--check must not create data-dir on disk, stat err=%v", err)
	}
}

func TestCheckDoesNotCreateDBInExistingDir(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"--check", "--data-dir", dir}, bytes.NewReader(nil), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("runCLI --check returned %d (stderr=%s)", code, stderr.String())
	}
	dbPath := filepath.Join(dir, defaultDBFilename)
	if _, err := os.Stat(dbPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("--check must not create automation.db on disk, stat err=%v", err)
	}
}

func TestStdioModeEndToEndRPCAndCleanStdout(t *testing.T) {
	dir := t.TempDir()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	var stderr bytes.Buffer

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cfg := Config{
		Stdio:       true,
		DataDir:     dir,
		IdleTimeout: 0,
	}
	done := make(chan error, 1)
	go func() {
		done <- runDaemon(ctx, cfg, inR, outW, &stderr)
	}()

	cli := ipc.NewClient(ipc.NewStdioConnWithClose(outR, inW, func() error {
		_ = inW.Close()
		return outR.Close()
	}), ipc.ClientConfig{})
	defer cli.Close()

	hello, err := cli.Hello(ctx, "neowarp-cli-test", "1.0")
	if err != nil {
		t.Fatalf("Hello: %v", err)
	}
	if hello.Server != "neowarpd" {
		t.Fatalf("unexpected hello: %+v", hello)
	}

	var status rpcv1.DaemonStatusResult
	if err := cli.Call(ctx, rpcv1.MethodDaemonStatus, nil, &status); err != nil {
		t.Fatalf("daemon.status: %v", err)
	}
	if status.PID == 0 || status.Draining || status.SchemaVersion != migrations.LatestVersion {
		t.Fatalf("unexpected daemon status: %+v", status)
	}

	var drain DrainReport
	if err := cli.Call(ctx, rpcv1.MethodDaemonDrain, map[string]any{"timeout_ms": 1000}, &drain); err != nil {
		t.Fatalf("daemon.drain: %v", err)
	}
	if !drain.DrainedCleanly || !drain.WriterLockReleased {
		t.Fatalf("unexpected drain report: %+v", drain)
	}

	_ = cli.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runDaemon returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stdio daemon did not exit after drain")
	}
}

func TestLocalEndpointDaemonAndSingleInstanceRejection(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var stderr1, stderr2 bytes.Buffer
	cfg := Config{
		DataDir:     dir,
		IdleTimeout: 0,
	}

	done1 := make(chan error, 1)
	go func() {
		done1 <- runDaemon(ctx, cfg, bytes.NewReader(nil), io.Discard, &stderr1)
	}()

	ep, err := ipc.DefaultEndpoint(dir)
	if err != nil {
		t.Fatalf("DefaultEndpoint: %v", err)
	}

	var cli *ipc.Client
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		dialCtx, dcancel := context.WithTimeout(ctx, 200*time.Millisecond)
		c, derr := ipc.Dial(dialCtx, ep, ipc.ClientConfig{})
		dcancel()
		if derr == nil {
			cli = c
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if cli == nil {
		t.Fatalf("could not connect to neowarpd at %+v (stderr=%s)", ep, stderr1.String())
	}
	defer cli.Close()

	err2 := runDaemon(ctx, cfg, bytes.NewReader(nil), io.Discard, &stderr2)
	if !errors.Is(err2, ipc.ErrInstanceAlreadyRunning) {
		t.Fatalf("expected 2nd concurrent neowarpd to fail with ErrInstanceAlreadyRunning, got %v", err2)
	}

	var resp map[string]any
	if err := cli.Call(ctx, rpcv1.MethodDaemonShutdown, nil, &resp); err != nil {
		t.Fatalf("daemon.shutdown: %v", err)
	}
	_ = cli.Close()

	select {
	case err := <-done1:
		if err != nil {
			t.Fatalf("daemon 1 returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("daemon 1 did not exit after daemon.shutdown")
	}
}

func dialDaemonWithRetry(
	t *testing.T, ctx context.Context, ep ipc.Endpoint, stderrBuf *syncBuffer,
) *ipc.Client {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		dialCtx, dcancel := context.WithTimeout(ctx, 200*time.Millisecond)
		c, err := ipc.Dial(dialCtx, ep, ipc.ClientConfig{})
		dcancel()
		if err == nil {
			return c
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("could not connect to neowarpd at %+v (stderr=%s)", ep, stderrBuf.String())
	return nil
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestE2EIdleAutoExitZeroLeftoverHandles(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "idle-daemon")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var stderr syncBuffer
	cfg := Config{
		DataDir:     dir,
		IdleTimeout: 150 * time.Millisecond,
	}
	done := make(chan error, 1)
	go func() {
		done <- runDaemonWithOptions(ctx, cfg, bytes.NewReader(nil), io.Discard, &stderr, daemonOptions{})
	}()

	ep, err := ipc.DefaultEndpoint(dir)
	if err != nil {
		t.Fatalf("DefaultEndpoint: %v", err)
	}

	cli := dialDaemonWithRetry(t, ctx, ep, &stderr)
	var st rpcv1.DaemonStatusResult
	if err := cli.Call(ctx, rpcv1.MethodDaemonStatus, nil, &st); err != nil {
		t.Fatalf("daemon.status: %v", err)
	}

	select {
	case err := <-done:
		t.Fatalf("daemon auto-exited while client was still connected: %v", err)
	case <-time.After(240 * time.Millisecond):
	}

	_ = cli.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("daemon returned error on idle auto-exit: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("daemon did not auto-exit after idle timeout (stderr=%s)", stderr.String())
	}

	lock, err := ipc.AcquireInstanceLock(dir)
	if err != nil {
		t.Fatalf("stale instance lock after idle exit: %v", err)
	}
	if err := lock.Release(); err != nil {
		t.Fatalf("release test lock: %v", err)
	}

	ln, err := ipc.Listen(ep)
	if err != nil {
		t.Fatalf("stale IPC pipe/socket handle after idle exit: %v", err)
	}
	if err := ln.Close(); err != nil {
		t.Fatalf("close test listener: %v", err)
	}

	dbPath := filepath.Join(dir, defaultDBFilename)
	db, err := store.Open(context.Background(), store.OpenOptions{Path: dbPath})
	if err != nil {
		t.Fatalf("reopen automation.db after idle exit: %v", err)
	}
	ver, err := db.SchemaVersion(context.Background())
	if closeErr := db.Close(); closeErr != nil {
		t.Fatalf("close reopened automation.db: %v", closeErr)
	}
	if err != nil || ver != migrations.LatestVersion {
		t.Fatalf("reopened SchemaVersion = (%d, %v), want %d", ver, err, migrations.LatestVersion)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("os.RemoveAll(%s) failed after idle exit (leaked file handles?): %v", dir, err)
	}
}

func TestE2ESecretRedactionNotifyAndLogs(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	envSecret := "nv_e2e_env_secret_8877665544"
	bearerSecret := "sk_live_e2e_bearer_secret_424242"
	jsonPassword := "SuperSecretE2EPassword!2026"

	var stderr syncBuffer
	cfg := Config{
		DataDir:     dir,
		IdleTimeout: 0,
	}
	done := make(chan error, 1)
	go func() {
		done <- runDaemonWithOptions(ctx, cfg, bytes.NewReader(nil), io.Discard, &stderr, daemonOptions{
			RedactConfig: redact.Config{
				InjectedEnv: map[string]string{
					"NEOWARP_SECRET_ENV": envSecret,
				},
			},
		})
	}()

	ep, err := ipc.DefaultEndpoint(dir)
	if err != nil {
		t.Fatalf("DefaultEndpoint: %v", err)
	}
	cli := dialDaemonWithRetry(t, ctx, ep, &stderr)
	defer cli.Close()

	rawPayload := `{"env_dump":"NEOWARP_SECRET_ENV=` + envSecret + `",` +
		`"http_header":"Authorization: Bearer ` + bearerSecret + `",` +
		`"db":{"password":"` + jsonPassword + `"}}`

	var notifyResp struct {
		OK          bool   `json:"ok"`
		PayloadJSON string `json:"payload_json"`
		Redacted    bool   `json:"redacted"`
	}
	if err := cli.Call(ctx, rpcv1.MethodEventNotify, map[string]any{
		"source":       "desktop",
		"event_type":   "view.log",
		"payload_json": rawPayload,
	}, &notifyResp); err != nil {
		t.Fatalf("event.notify: %v", err)
	}
	if !notifyResp.OK || !notifyResp.Redacted || !strings.Contains(notifyResp.PayloadJSON, "[REDACTED") {
		t.Fatalf("expected ok & redacted event notify response, got %+v", notifyResp)
	}

	secrets := []string{envSecret, bearerSecret, jsonPassword}
	for _, s := range secrets {
		if strings.Contains(notifyResp.PayloadJSON, s) {
			t.Fatalf("RPC response leaked plaintext secret %q: %s", s, notifyResp.PayloadJSON)
		}
	}

	if err := cli.Call(ctx, rpcv1.MethodDaemonShutdown, nil, nil); err != nil {
		t.Fatalf("daemon.shutdown: %v", err)
	}
	_ = cli.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("daemon exit err: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("daemon did not exit after shutdown")
	}

	logs := stderr.String()
	for _, s := range secrets {
		if strings.Contains(logs, s) {
			t.Fatalf("plaintext secret %q leaked into daemon stderr logs: %s", s, logs)
		}
	}
}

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

func TestProjectRemoveClosesWorkspaceChatSessions(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: t.TempDir(), IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	cli := attachTestIPCClient(t, ctx, d, nil)
	projDir := filepath.Join(t.TempDir(), "proj-rm")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatalf("mkdir projDir: %v", err)
	}

	var added rpcv1.ProjectAddResult
	if err := cli.Call(ctx, rpcv1.MethodProjectAdd, rpcv1.ProjectAddParams{
		Mode: "existing",
		Path: projDir,
	}, &added); err != nil {
		t.Fatalf("project.add: %v", err)
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id":            "s-proj-bound",
		"workspace_id":  added.MainWorkspace.ID,
		"workspace_dir": projDir,
		"provider_kind": "codex",
	}, nil); err != nil {
		t.Fatalf("chat.session.create: %v", err)
	}

	if err := cli.Call(ctx, rpcv1.MethodProjectRemove, rpcv1.ProjectRemoveParams{
		ProjectID: added.Project.ID,
	}, nil); err != nil {
		t.Fatalf("project.remove: %v", err)
	}

	var claimStatus string
	var closedAt string
	if err := d.lazyDB.QueryRowContext(
		ctx, `SELECT claim_status, COALESCE(closed_at, '') FROM chat_sessions WHERE id = 's-proj-bound'`,
	).Scan(&claimStatus, &closedAt); err != nil {
		t.Fatalf("query chat_sessions: %v", err)
	}
	if claimStatus != "closed" || closedAt == "" {
		t.Fatalf("project.remove must close workspace chat sessions: status=%q closed_at=%q", claimStatus, closedAt)
	}
}

type daemonTestAdapter struct {
	openFn func(context.Context, adapters.SessionConfig) (adapters.LiveSession, error)
}

func (a *daemonTestAdapter) Kind() string { return "codex" }
func (a *daemonTestAdapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{AdapterID: "codex", Provider: "codex"}
}
func (a *daemonTestAdapter) ProbeModels(context.Context, catalog.Scope) (catalog.ProbeResult, error) {
	return catalog.ProbeResult{}, nil
}
func (a *daemonTestAdapter) Open(ctx context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	return a.openFn(ctx, cfg)
}

type daemonTestLiveSession struct {
	id     string
	sendFn func(context.Context, adapters.PromptRequest) error
}

func (s *daemonTestLiveSession) SessionID() string { return s.id }
func (s *daemonTestLiveSession) Send(ctx context.Context, req adapters.PromptRequest) error {
	if s.sendFn != nil {
		return s.sendFn(ctx, req)
	}
	return nil
}
func (s *daemonTestLiveSession) Interrupt(context.Context) error                { return nil }
func (s *daemonTestLiveSession) SetModel(context.Context, string, string) error { return nil }
func (s *daemonTestLiveSession) SetPermissionMode(context.Context, adapters.PermissionMode) error {
	return nil
}
func (s *daemonTestLiveSession) Close(context.Context) error { return nil }

func TestDaemonHelloStatusActiveWorkDrainSafetyAndIdleGuard(t *testing.T) {
	t.Setenv("NEOWARP_ADE_ACTIVE_VERSION", "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var onEvent func(adapters.SessionEvent)
	turnReady := make(chan struct{}, 1)
	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: t.TempDir(), IdleTimeout: 100 * time.Millisecond},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{
			EnableLiveAdapters: true,
			AdapterFactory: func(string) (adapters.Adapter, error) {
				return &daemonTestAdapter{
					openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
						onEvent = cfg.OnEvent
						return &daemonTestLiveSession{
							id: "busy-turn",
							sendFn: func(_ context.Context, _ adapters.PromptRequest) error {
								cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-busy-1"})
								select {
								case turnReady <- struct{}{}:
								default:
								}
								return nil
							},
						}, nil
					},
				}, nil
			},
		},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	cli := attachTestIPCClient(t, ctx, d, nil)
	hello, err := cli.Hello(ctx, "desktop-v2", "1.0")
	if err != nil {
		t.Fatalf("Hello: %v", err)
	}
	if hello.Version != version || len(hello.BinaryHash) != 64 || len(hello.Features) == 0 {
		t.Fatalf("unexpected hello metadata: %+v", hello)
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id": "s-busy", "workspace_dir": t.TempDir(), "provider_kind": "codex",
	}, nil); err != nil {
		t.Fatalf("chat.session.create: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, map[string]any{
		"session_id": "s-busy", "message_id": "m-busy-1", "text": "hold turn",
	}, nil); err != nil {
		t.Fatalf("chat.session.send: %v", err)
	}
	<-turnReady

	var st rpcv1.DaemonStatusResult
	if err := cli.Call(ctx, rpcv1.MethodDaemonStatus, nil, &st); err != nil {
		t.Fatalf("daemon.status: %v", err)
	}
	if st.Version != version || st.BinaryHash != hello.BinaryHash ||
		st.ActiveChatTurns != 1 || st.ActiveTasks != 1 || st.AttachedClients != 1 {
		t.Fatalf("unexpected busy daemon.status: %+v", st)
	}

	var drainBusy rpcv1.DaemonDrainResult
	if err := cli.Call(ctx, rpcv1.MethodDaemonDrain, rpcv1.DaemonDrainParams{TimeoutMs: 500}, &drainBusy); err != nil {
		t.Fatalf("non-force daemon.drain: %v", err)
	}
	if drainBusy.DrainedCleanly || !drainBusy.Busy || drainBusy.ActiveChatTurns != 1 || drainBusy.WriterLockReleased {
		t.Fatalf("non-force drain must report busy without draining: %+v", drainBusy)
	}
	if d.draining.Load() || d.chatSvc == nil {
		t.Fatal("non-force busy drain mutated draining state or closed chatSvc")
	}

	var drainWaitTimeout rpcv1.DaemonDrainResult
	if err := cli.Call(ctx, rpcv1.MethodDaemonDrain, rpcv1.DaemonDrainParams{
		TimeoutMs: 120,
		Wait:      true,
	}, &drainWaitTimeout); err != nil {
		t.Fatalf("wait daemon.drain timeout: %v", err)
	}
	if drainWaitTimeout.DrainedCleanly || !drainWaitTimeout.Busy {
		t.Fatalf("wait drain should time out busy, got %+v", drainWaitTimeout)
	}

	_ = cli.Close()
	select {
	case <-ctx.Done():
		t.Fatal("daemon exited on idle timer while active chat turn was still running")
	case <-time.After(260 * time.Millisecond):
	}

	cli2 := attachTestIPCClient(t, ctx, d, nil)
	defer cli2.Close()

	waitDrainDone := make(chan rpcv1.DaemonDrainResult, 1)
	go func() {
		var rep rpcv1.DaemonDrainResult
		_ = cli2.Call(ctx, rpcv1.MethodDaemonDrain, rpcv1.DaemonDrainParams{
			TimeoutMs: 2000,
			Wait:      true,
		}, &rep)
		waitDrainDone <- rep
	}()
	time.Sleep(60 * time.Millisecond)
	onEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-busy-1"})

	select {
	case rep := <-waitDrainDone:
		if !rep.DrainedCleanly || rep.Busy || !rep.WriterLockReleased {
			t.Fatalf("wait drain after turn completion failed: %+v", rep)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("wait drain did not complete after active turn finished")
	}
}

func TestFeedConnScopedDisconnectLeaseCleanup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: t.TempDir(), IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	pullCmd := []string{"/bin/sh", "-c", "echo '{}'"}
	if runtime.GOOS == "windows" {
		pullCmd = []string{"cmd", "/c", "echo", "{}"}
	}
	sup := d.ensureFeedSupervisor()
	spec := home.FeedSpec{
		ID:         home.ScopedBoardKey("board-disc", "stat"),
		Slug:       "stat",
		Mode:       home.FeedModePull,
		Command:    pullCmd,
		IntervalMS: 60000,
	}
	if _, err := sup.Register("bot-1", feeds.ScopeBoard, "board-disc", spec); err != nil {
		t.Fatalf("Register feed: %v", err)
	}

	cli1 := attachTestIPCClient(t, ctx, d, nil)
	cli2 := attachTestIPCClient(t, ctx, d, nil)

	if err := cli1.Call(ctx, rpcv1.MethodFeedLeaseAcquire, map[string]any{
		"feed_id": spec.ID, "client_id": "desktop-1-a1", "owner_id": "board-disc",
	}, nil); err != nil {
		t.Fatalf("cli1 feed.lease.acquire: %v", err)
	}
	if err := cli2.Call(ctx, rpcv1.MethodFeedLeaseAcquire, map[string]any{
		"feed_id": spec.ID, "client_id": "desktop-2-b2", "owner_id": "board-disc",
	}, nil); err != nil {
		t.Fatalf("cli2 feed.lease.acquire: %v", err)
	}

	var st rpcv1.DaemonStatusResult
	if err := cli2.Call(ctx, rpcv1.MethodDaemonStatus, nil, &st); err != nil {
		t.Fatalf("daemon.status: %v", err)
	}
	if st.ActiveFeedLeases != 2 || st.ActiveFeedWorkers != 1 || st.AttachedClients != 2 {
		t.Fatalf("unexpected feed stats with 2 clients: %+v", st)
	}

	_ = cli1.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if err := cli2.Call(ctx, rpcv1.MethodDaemonStatus, nil, &st); err == nil && st.ActiveFeedLeases == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if st.ActiveFeedLeases != 1 || st.ActiveFeedWorkers != 1 {
		t.Fatalf("disconnecting cli1 must release only cli1 leases: %+v", st)
	}

	_ = cli2.Close()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_, l := sup.Stats()
		if l == 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	w, l := sup.Stats()
	if l != 0 || w != 1 {
		t.Fatalf("after cli2 disconnect, expected leases=0 and worker=1 in grace window, got (w=%d, l=%d)", w, l)
	}
	fst, err := sup.Status(spec.ID)
	if err != nil || fst.State != feeds.StateIdleGrace {
		t.Fatalf("expected feed in idle_grace after disconnect, got (%+v, %v)", fst, err)
	}
}

func TestDaemonToolsRoleAndSideBySideHandoffDrain(t *testing.T) {
	t.Run("tools_role_coexists_with_primary_and_limits_methods", func(t *testing.T) {
		dataDir := t.TempDir()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		toolsReady := make(chan struct{})
		toolsErr := make(chan error, 1)
		go func() {
			toolsErr <- runDaemonWithOptions(
				ctx,
				Config{DataDir: dataDir, Role: RoleTools, IdleTimeout: 0},
				strings.NewReader(""), io.Discard, io.Discard,
				daemonOptions{OnReady: func(_ *Daemon) { close(toolsReady) }},
			)
		}()
		<-toolsReady

		toolsEP, err := ipc.NamedEndpoint(dataDir, "tools")
		if err != nil {
			t.Fatalf("NamedEndpoint(tools): %v", err)
		}
		var toolsCli *ipc.Client
		dl := time.Now().Add(3 * time.Second)
		for time.Now().Before(dl) {
			toolsCli, err = ipc.Dial(ctx, toolsEP, ipc.ClientConfig{})
			if err == nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if err != nil {
			t.Fatalf("dial tools daemon: %v", err)
		}
		defer toolsCli.Close()

		var st rpcv1.DaemonStatusResult
		if err := toolsCli.Call(ctx, rpcv1.MethodDaemonStatus, nil, &st); err != nil {
			t.Fatalf("tools daemon.status: %v", err)
		}
		if st.Role != RoleTools {
			t.Fatalf("tools daemon role = %q, want %q", st.Role, RoleTools)
		}
		if err := toolsCli.Call(ctx, rpcv1.MethodBoardList, nil, nil); err != nil {
			t.Fatalf("tools board.list failed: %v", err)
		}
		err = toolsCli.Call(ctx, rpcv1.MethodChatSessionList, nil, nil)
		var rpcErr *rpcv1.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodeMethodNotFound {
			t.Fatalf("tools role should not expose chat methods; got err=%v", err)
		}

		cancel()
		select {
		case err := <-toolsErr:
			if err != nil {
				t.Fatalf("tools daemon exit error: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("tools daemon did not exit after cancel")
		}
	})

	t.Run("side_by_side_handoff_frees_primary_endpoint_mid_turn", func(t *testing.T) {
		dataDir := t.TempDir()
		ctx1, cancel1 := context.WithCancel(context.Background())
		defer cancel1()

		turnReady := make(chan struct{}, 1)
		var onEventMu sync.Mutex
		var onEvent func(adapters.SessionEvent)

		d1Ready := make(chan struct{})
		d1Err := make(chan error, 1)
		go func() {
			d1Err <- runDaemonWithOptions(
				ctx1,
				Config{DataDir: dataDir, IdleTimeout: 0},
				strings.NewReader(""), io.Discard, io.Discard,
				daemonOptions{
					EnableLiveAdapters: true,
					OnReady:            func(_ *Daemon) { close(d1Ready) },
					AdapterFactory: func(_ string) (adapters.Adapter, error) {
						return &daemonTestAdapter{
							openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
								onEventMu.Lock()
								onEvent = cfg.OnEvent
								onEventMu.Unlock()
								return &daemonTestLiveSession{
									id: "handoff-turn",
									sendFn: func(_ context.Context, _ adapters.PromptRequest) error {
										cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-handoff-1"})
										select {
										case turnReady <- struct{}{}:
										default:
										}
										return nil
									},
								}, nil
							},
						}, nil
					},
				},
			)
		}()
		<-d1Ready

		primaryEP, err := ipc.DefaultEndpoint(dataDir)
		if err != nil {
			t.Fatalf("DefaultEndpoint: %v", err)
		}
		var cli1 *ipc.Client
		dl := time.Now().Add(3 * time.Second)
		for time.Now().Before(dl) {
			cli1, err = ipc.Dial(ctx1, primaryEP, ipc.ClientConfig{})
			if err == nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if err != nil {
			t.Fatalf("dial daemon1: %v", err)
		}

		wsDir := t.TempDir()
		if err := cli1.Call(ctx1, rpcv1.MethodChatSessionCreate, map[string]any{
			"id": "s-handoff", "workspace_dir": wsDir, "provider_kind": "codex",
		}, nil); err != nil {
			t.Fatalf("chat.session.create: %v", err)
		}
		if err := cli1.Call(ctx1, rpcv1.MethodChatSessionSend, map[string]any{
			"session_id": "s-handoff", "message_id": "m-ho-1", "text": "hold mid turn",
		}, nil); err != nil {
			t.Fatalf("chat.session.send: %v", err)
		}
		<-turnReady

		var drainRes rpcv1.DaemonDrainResult
		if err := cli1.Call(ctx1, rpcv1.MethodDaemonDrain, rpcv1.DaemonDrainParams{
			Mode:      "handoff",
			TimeoutMs: 5000,
		}, &drainRes); err != nil {
			t.Fatalf("daemon.drain handoff: %v", err)
		}
		if !drainRes.HandoffAccepted || drainRes.DrainingEndpointAddress == "" ||
			drainRes.DrainingEndpointAddress == primaryEP.Address {
			t.Fatalf("unexpected handoff drain result: %+v", drainRes)
		}
		if len(drainRes.DrainingSessionIDs) != 1 || drainRes.DrainingSessionIDs[0] != "s-handoff" {
			t.Fatalf("DrainingSessionIDs = %v, want [s-handoff]", drainRes.DrainingSessionIDs)
		}

		leases := ipc.ListLiveHostLeases(dataDir, "neowarpd")
		if len(leases) == 0 || !leases[0].Draining {
			t.Fatalf("expected live draining lease, got leases=%+v", leases)
		}

		drainEP := ipc.Endpoint{
			Kind:    ipc.TransportKind(drainRes.DrainingEndpointKind),
			Address: drainRes.DrainingEndpointAddress,
		}
		var evMu sync.Mutex
		var gotDone bool
		drainCli, err := ipc.Dial(context.Background(), drainEP, ipc.ClientConfig{
			OnNotification: func(method string, params json.RawMessage) {
				if method != rpcv1.MethodChatEvent {
					return
				}
				var msg struct {
					SessionID string `json:"session_id"`
					Event     struct {
						TurnRunning bool `json:"turn_running"`
					} `json:"event"`
				}
				if json.Unmarshal(params, &msg) == nil && msg.SessionID == "s-handoff" && !msg.Event.TurnRunning {
					evMu.Lock()
					gotDone = true
					evMu.Unlock()
				}
			},
		})
		if err != nil {
			t.Fatalf("dial draining endpoint %s: %v", drainEP.Address, err)
		}
		defer drainCli.Close()
		if err := drainCli.Call(context.Background(), rpcv1.MethodChatSubscribe, map[string]any{
			"session_id": "s-handoff", "include_live_snapshot": true,
		}, nil); err != nil {
			t.Fatalf("drain chat.subscribe: %v", err)
		}

		err = drainCli.Call(context.Background(), rpcv1.MethodChatSessionCreate, map[string]any{
			"id": "s-reject", "workspace_dir": wsDir, "provider_kind": "codex",
		}, nil)
		var rpcErr *rpcv1.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != rpcv1.CodePluginDraining {
			t.Fatalf("draining daemon must reject new chat.session.create with CodePluginDraining, got %v", err)
		}

		_ = cli1.Close()

		ctx2, cancel2 := context.WithCancel(context.Background())
		defer cancel2()
		d2Ready := make(chan struct{})
		d2Err := make(chan error, 1)
		go func() {
			d2Err <- runDaemonWithOptions(
				ctx2,
				Config{DataDir: dataDir, IdleTimeout: 0},
				strings.NewReader(""), io.Discard, io.Discard,
				daemonOptions{OnReady: func(_ *Daemon) { close(d2Ready) }},
			)
		}()
		select {
		case <-d2Ready:
		case err := <-d2Err:
			t.Fatalf("daemon2 failed to start side-by-side while daemon1 draining: %v", err)
		case <-time.After(4 * time.Second):
			t.Fatal("timed out waiting for daemon2 ready while daemon1 draining")
		}

		var cli2 *ipc.Client
		dl = time.Now().Add(3 * time.Second)
		for time.Now().Before(dl) {
			cli2, err = ipc.Dial(ctx2, primaryEP, ipc.ClientConfig{})
			if err == nil {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		if err != nil {
			t.Fatalf("dial daemon2 on primary endpoint: %v", err)
		}
		defer cli2.Close()

		if err := cli2.Call(ctx2, rpcv1.MethodChatSessionCreate, map[string]any{
			"id": "s-new-primary", "workspace_dir": wsDir, "provider_kind": "codex",
		}, nil); err != nil {
			t.Fatalf("daemon2 chat.session.create failed while daemon1 draining: %v", err)
		}

		onEventMu.Lock()
		emitFn := onEvent
		onEventMu.Unlock()
		emitFn(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-handoff-1"})

		dl = time.Now().Add(4 * time.Second)
		for time.Now().Before(dl) {
			evMu.Lock()
			done := gotDone
			evMu.Unlock()
			if done {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		evMu.Lock()
		done := gotDone
		evMu.Unlock()
		if !done {
			t.Fatal("drainCli did not receive final !TurnRunning event from draining daemon1")
		}

		select {
		case err := <-d1Err:
			if err != nil {
				t.Fatalf("daemon1 handoff exit error: %v", err)
			}
		case <-time.After(4 * time.Second):
			t.Fatal("daemon1 did not auto-exit after its draining turn finished")
		}

		var st2 rpcv1.DaemonStatusResult
		if err := cli2.Call(ctx2, rpcv1.MethodDaemonStatus, nil, &st2); err != nil {
			t.Fatalf("daemon2 status after daemon1 exit: %v", err)
		}
		cancel2()
		<-d2Err
	})
}

func TestResolveVersionFromExe(t *testing.T) {
	cases := []struct {
		path string
		want string
	}{
		{path: `C:\Users\alice\AppData\Local\NeoWarp\versions\1.2.3\neowarpd.exe`, want: "1.2.3"},
		{path: `/opt/neowarp/versions/2.0.0-rc.1/bin/neowarpd`, want: "2.0.0-rc.1"},
		{path: `D:\dev\NeoWarp\bin\neowarpd.exe`, want: ""},
		{path: "", want: ""},
	}
	for _, tc := range cases {
		if got := ipc.ResolveExecutableVersion(tc.path); got != tc.want {
			t.Fatalf("ipc.ResolveExecutableVersion(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}

func TestHandoffDrainHardening(t *testing.T) {
	dialWithRetry := func(t *testing.T, ctx context.Context, ep ipc.Endpoint) *ipc.Client {
		t.Helper()
		dl := time.Now().Add(3 * time.Second)
		var lastErr error
		for time.Now().Before(dl) {
			cli, err := ipc.Dial(ctx, ep, ipc.ClientConfig{})
			if err == nil {
				return cli
			}
			lastErr = err
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("dial %s: %v", ep.Address, lastErr)
		return nil
	}

	t.Run("keeps_ade_mcp_alive_and_enforces_drain_guards", func(t *testing.T) {
		dataDir := t.TempDir()
		ctx1, cancel1 := context.WithCancel(context.Background())
		defer cancel1()

		turnReady := make(chan struct{}, 1)
		var d1 *Daemon
		d1Ready := make(chan struct{})
		d1Err := make(chan error, 1)
		go func() {
			d1Err <- runDaemonWithOptions(
				ctx1,
				Config{DataDir: dataDir, IdleTimeout: 0},
				strings.NewReader(""), io.Discard, io.Discard,
				daemonOptions{
					EnableLiveAdapters: true,
					OnReady: func(d *Daemon) {
						d1 = d
						close(d1Ready)
					},
					AdapterFactory: func(_ string) (adapters.Adapter, error) {
						return &daemonTestAdapter{
							openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
								return &daemonTestLiveSession{
									id: "mcp-drain-sess",
									sendFn: func(_ context.Context, _ adapters.PromptRequest) error {
										cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-mcp-1"})
										select {
										case turnReady <- struct{}{}:
										default:
										}
										return nil
									},
								}, nil
							},
						}, nil
					},
				},
			)
		}()
		<-d1Ready

		primaryEP, err := ipc.DefaultEndpoint(dataDir)
		if err != nil {
			t.Fatalf("DefaultEndpoint: %v", err)
		}
		cli1 := dialWithRetry(t, ctx1, primaryEP)

		var scResp struct {
			MCPURL        string `json:"mcp_url"`
			ExternalToken string `json:"external_token"`
		}
		if err := cli1.Call(ctx1, rpcv1.MethodDaemonSelfControlSet, map[string]any{
			"plugin_enabled":           true,
			"external_clients_enabled": true,
		}, &scResp); err != nil {
			t.Fatalf("daemon.self_control.set: %v", err)
		}
		if scResp.MCPURL == "" || scResp.ExternalToken == "" {
			t.Fatalf("expected active MCP URL and token, got %+v", scResp)
		}

		wsDir := t.TempDir()
		if err := cli1.Call(ctx1, rpcv1.MethodChatSessionCreate, map[string]any{
			"id": "s-mcp-drain", "workspace_dir": wsDir, "provider_kind": "codex",
		}, nil); err != nil {
			t.Fatalf("chat.session.create pinned: %v", err)
		}
		if err := cli1.Call(ctx1, rpcv1.MethodChatSessionCreate, map[string]any{
			"id": "s-other", "workspace_dir": wsDir, "provider_kind": "codex",
		}, nil); err != nil {
			t.Fatalf("chat.session.create other: %v", err)
		}
		if err := cli1.Call(ctx1, rpcv1.MethodChatSessionSend, map[string]any{
			"session_id": "s-mcp-drain", "message_id": "m-mcp-1", "text": "hold",
		}, nil); err != nil {
			t.Fatalf("chat.session.send: %v", err)
		}
		<-turnReady

		var drainRes rpcv1.DaemonDrainResult
		if err := cli1.Call(ctx1, rpcv1.MethodDaemonDrain, rpcv1.DaemonDrainParams{
			Mode: "handoff", TimeoutMs: 5000,
		}, &drainRes); err != nil {
			t.Fatalf("daemon.drain handoff: %v", err)
		}
		if !drainRes.HandoffAccepted {
			t.Fatalf("expected HandoffAccepted=true, got %+v", drainRes)
		}
		if d1.botsSuspended.Load() {
			t.Fatal("handoff drain must not set botsSuspended=true")
		}

		initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","clientInfo":{"name":"t","version":"1"}}}`
		req, err := http.NewRequest(http.MethodPost, scResp.MCPURL, strings.NewReader(initBody))
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+scResp.ExternalToken)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST /ade/mcp during handoff drain failed: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST /ade/mcp during handoff drain status=%d, want 200", resp.StatusCode)
		}

		drainEP := ipc.Endpoint{
			Kind:    ipc.TransportKind(drainRes.DrainingEndpointKind),
			Address: drainRes.DrainingEndpointAddress,
		}
		drainCli := dialWithRetry(t, context.Background(), drainEP)
		defer drainCli.Close()
		_ = cli1.Close()

		assertDrainingErr := func(method string, params any) {
			t.Helper()
			callErr := drainCli.Call(context.Background(), method, params, nil)
			var rerr *rpcv1.Error
			if !errors.As(callErr, &rerr) || rerr.Code != rpcv1.CodePluginDraining {
				t.Fatalf("%s on draining daemon got err=%v, want CodePluginDraining", method, callErr)
			}
		}
		assertDrainingErr(rpcv1.MethodChatSessionStop, map[string]any{"session_id": "s-other"})
		assertDrainingErr(rpcv1.MethodChatSessionUpdate, map[string]any{"session_id": "s-other", "title": "nope"})
		assertDrainingErr(rpcv1.MethodChatSessionFork, map[string]any{"source_session_id": "s-other", "through_item_id": "x"})
		assertDrainingErr(rpcv1.MethodChatSwarmWatch, map[string]any{"session_id": "s-other"})
		assertDrainingErr(rpcv1.MethodBotCreate, rpcv1.BotCreateParams{Slug: "reject-bot", Name: "Reject", Agent: "codex"})

		if err := drainCli.Call(context.Background(), rpcv1.MethodChatSessionStop, map[string]any{
			"session_id": "s-mcp-drain",
		}, nil); err != nil {
			t.Fatalf("pinned session stop on draining pipe failed: %v", err)
		}

		select {
		case err := <-d1Err:
			if err != nil {
				t.Fatalf("daemon1 exit error: %v", err)
			}
		case <-time.After(4 * time.Second):
			t.Fatal("daemon1 did not exit after pinned turn stopped")
		}
	})

	t.Run("pid_scoped_orch_workers_and_policy_approval_drain", func(t *testing.T) {
		dataDir := t.TempDir()
		wsDir := t.TempDir()
		ctx1, cancel1 := context.WithCancel(context.Background())
		defer cancel1()

		var d1 *Daemon
		d1Ready := make(chan struct{})
		d1Err := make(chan error, 1)
		go func() {
			d1Err <- runDaemonWithOptions(
				ctx1,
				Config{DataDir: dataDir, IdleTimeout: 0},
				strings.NewReader(""), io.Discard, io.Discard,
				daemonOptions{OnReady: func(d *Daemon) {
					d1 = d
					close(d1Ready)
				}},
			)
		}()
		<-d1Ready

		primaryEP, err := ipc.DefaultEndpoint(dataDir)
		if err != nil {
			t.Fatalf("DefaultEndpoint: %v", err)
		}
		cli1 := dialWithRetry(t, ctx1, primaryEP)

		var bot bots.Bot
		if err := cli1.Call(ctx1, rpcv1.MethodBotCreate, rpcv1.BotCreateParams{
			Slug: "orch-drain-bot", Name: "Orch Drain Bot", Agent: "codex",
		}, &bot); err != nil {
			t.Fatalf("bot.create: %v", err)
		}
		if err := cli1.Call(ctx1, rpcv1.MethodChatSessionCreate, map[string]any{
			"id": "s-worker-1", "workspace_dir": wsDir, "provider_kind": "codex",
		}, nil); err != nil {
			t.Fatalf("chat.session.create s-worker-1: %v", err)
		}
		if err := cli1.Call(ctx1, rpcv1.MethodChatSessionCreate, map[string]any{
			"id": "s-worker-2", "workspace_dir": wsDir, "provider_kind": "codex",
		}, nil); err != nil {
			t.Fatalf("chat.session.create s-worker-2: %v", err)
		}
		var run control.Run
		if err := cli1.Call(ctx1, rpcv1.MethodBotOrchRunCreate, map[string]any{
			"bot_id": bot.ID, "objective": "drain test",
		}, &run); err != nil {
			t.Fatalf("bot.orchestration.runCreate: %v", err)
		}
		var w1 control.WorkerDispatch
		if err := cli1.Call(ctx1, rpcv1.MethodBotOrchWorkerStart, map[string]any{
			"run_id": run.ID, "bot_id": bot.ID, "chat_session_id": "s-worker-1", "agent": "codex", "spec": "work 1",
		}, &w1); err != nil {
			t.Fatalf("workerStart w1: %v", err)
		}

		dec, err := d1.policyEngine().Evaluate(ctx1, policy.ActionRequest{
			RequestID:    "req-drain-appr",
			RunID:        "session:s-appr-1",
			StepID:       "step-1",
			BotID:        bot.ID,
			Initiator:    policy.InitiatorHandoff,
			Action:       policy.ActionCreateDraftPR,
			WorktreeRoot: wsDir,
			PlanDigest:   "digest-1",
			PlanMaxLevel: policy.LevelL2,
		}, nil)
		if err != nil || dec.Outcome != policy.DecisionRequireApproval {
			t.Fatalf("Evaluate pending approval: dec=%+v err=%v", dec, err)
		}

		var drainRes rpcv1.DaemonDrainResult
		if err := cli1.Call(ctx1, rpcv1.MethodDaemonDrain, rpcv1.DaemonDrainParams{
			Mode: "handoff", TimeoutMs: 5000,
		}, &drainRes); err != nil {
			t.Fatalf("daemon.drain handoff: %v", err)
		}
		if !drainRes.HandoffAccepted || drainRes.ActiveOrchWorkers != 1 {
			t.Fatalf("unexpected drainRes: %+v", drainRes)
		}
		if !slices.Contains(drainRes.DrainingSessionIDs, "s-worker-1") ||
			!slices.Contains(drainRes.DrainingSessionIDs, "s-appr-1") {
			t.Fatalf("DrainingSessionIDs = %v, want s-worker-1 and s-appr-1", drainRes.DrainingSessionIDs)
		}
		if !slices.Contains(drainRes.PendingApprovalIDs, "req-drain-appr") {
			t.Fatalf("PendingApprovalIDs = %v, want req-drain-appr", drainRes.PendingApprovalIDs)
		}

		drainEP := ipc.Endpoint{
			Kind:    ipc.TransportKind(drainRes.DrainingEndpointKind),
			Address: drainRes.DrainingEndpointAddress,
		}
		drainCli := dialWithRetry(t, context.Background(), drainEP)
		defer drainCli.Close()
		_ = cli1.Close()

		ctx2, cancel2 := context.WithCancel(context.Background())
		defer cancel2()
		d2Ready := make(chan struct{})
		d2Err := make(chan error, 1)
		go func() {
			d2Err <- runDaemonWithOptions(
				ctx2,
				Config{DataDir: dataDir, IdleTimeout: 0},
				strings.NewReader(""), io.Discard, io.Discard,
				daemonOptions{OnReady: func(_ *Daemon) { close(d2Ready) }},
			)
		}()
		select {
		case <-d2Ready:
		case err := <-d2Err:
			t.Fatalf("daemon2 failed to start: %v", err)
		case <-time.After(4 * time.Second):
			t.Fatal("timed out waiting for daemon2")
		}
		cli2 := dialWithRetry(t, ctx2, primaryEP)
		defer cli2.Close()

		var w2 control.WorkerDispatch
		if err := cli2.Call(ctx2, rpcv1.MethodBotOrchWorkerStart, map[string]any{
			"run_id": run.ID, "bot_id": bot.ID, "chat_session_id": "s-worker-2", "agent": "codex", "spec": "work 2",
		}, &w2); err != nil {
			t.Fatalf("daemon2 workerStart w2: %v", err)
		}

		var st1, st2 rpcv1.DaemonStatusResult
		if err := drainCli.Call(context.Background(), rpcv1.MethodDaemonStatus, nil, &st1); err != nil {
			t.Fatalf("daemon1 status: %v", err)
		}
		if err := cli2.Call(ctx2, rpcv1.MethodDaemonStatus, nil, &st2); err != nil {
			t.Fatalf("daemon2 status: %v", err)
		}
		if st1.ActiveOrchWorkers != 1 || st2.ActiveOrchWorkers != 1 {
			t.Fatalf("PID-scoped orch workers mismatch: d1=%d d2=%d (want 1 and 1)", st1.ActiveOrchWorkers, st2.ActiveOrchWorkers)
		}

		if err := drainCli.Call(context.Background(), rpcv1.MethodBotOrchWorkerStop, map[string]any{
			"dispatch_id": w1.DispatchID,
		}, nil); err != nil {
			t.Fatalf("stop w1 on draining pipe: %v", err)
		}
		if err := drainCli.Call(context.Background(), rpcv1.MethodApprovalResolve, map[string]any{
			"request_id": "req-drain-appr",
			"decision":   "approve",
			"actor":      "alice",
		}, nil); err != nil {
			t.Fatalf("approval.resolve on draining pipe: %v", err)
		}

		select {
		case err := <-d1Err:
			if err != nil {
				t.Fatalf("daemon1 exit error: %v", err)
			}
		case <-time.After(4 * time.Second):
			t.Fatal("daemon1 zombied by daemon2 worker instead of exiting cleanly")
		}

		if err := cli2.Call(ctx2, rpcv1.MethodDaemonStatus, nil, &st2); err != nil {
			t.Fatalf("daemon2 status after d1 exit: %v", err)
		}
		if st2.ActiveOrchWorkers != 1 {
			t.Fatalf("daemon2 ActiveOrchWorkers = %d, want 1", st2.ActiveOrchWorkers)
		}
		cancel2()
		<-d2Err
	})

	t.Run("lingering_primary_clients_closed_before_lock_release", func(t *testing.T) {
		dataDir := t.TempDir()
		ctx1, cancel1 := context.WithCancel(context.Background())
		defer cancel1()

		turnReady := make(chan struct{}, 1)
		var onEventMu sync.Mutex
		var emitFn func(adapters.SessionEvent)
		d1Ready := make(chan struct{})
		d1Err := make(chan error, 1)
		go func() {
			d1Err <- runDaemonWithOptions(
				ctx1,
				Config{DataDir: dataDir, IdleTimeout: 0},
				strings.NewReader(""), io.Discard, io.Discard,
				daemonOptions{
					EnableLiveAdapters: true,
					OnReady:            func(_ *Daemon) { close(d1Ready) },
					AdapterFactory: func(_ string) (adapters.Adapter, error) {
						return &daemonTestAdapter{
							openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
								onEventMu.Lock()
								emitFn = cfg.OnEvent
								onEventMu.Unlock()
								return &daemonTestLiveSession{
									id: "linger-turn",
									sendFn: func(_ context.Context, _ adapters.PromptRequest) error {
										cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-linger-1"})
										select {
										case turnReady <- struct{}{}:
										default:
										}
										return nil
									},
								}, nil
							},
						}, nil
					},
				},
			)
		}()
		<-d1Ready

		primaryEP, err := ipc.DefaultEndpoint(dataDir)
		if err != nil {
			t.Fatalf("DefaultEndpoint: %v", err)
		}
		cli1 := dialWithRetry(t, ctx1, primaryEP)
		defer cli1.Close()
		cliOther := dialWithRetry(t, ctx1, primaryEP)
		defer cliOther.Close()

		wsDir := t.TempDir()
		if err := cli1.Call(ctx1, rpcv1.MethodChatSessionCreate, map[string]any{
			"id": "s-linger", "workspace_dir": wsDir, "provider_kind": "codex",
		}, nil); err != nil {
			t.Fatalf("chat.session.create: %v", err)
		}
		if err := cli1.Call(ctx1, rpcv1.MethodChatSessionSend, map[string]any{
			"session_id": "s-linger", "message_id": "m-linger-1", "text": "hold",
		}, nil); err != nil {
			t.Fatalf("chat.session.send: %v", err)
		}
		<-turnReady

		var drainRes rpcv1.DaemonDrainResult
		if err := cli1.Call(ctx1, rpcv1.MethodDaemonDrain, rpcv1.DaemonDrainParams{
			Mode: "handoff", TimeoutMs: 5000,
		}, &drainRes); err != nil {
			t.Fatalf("daemon.drain handoff: %v", err)
		}
		if !drainRes.HandoffAccepted {
			t.Fatalf("expected HandoffAccepted=true, got %+v", drainRes)
		}

		select {
		case <-cliOther.Done():
		case <-time.After(1500 * time.Millisecond):
			t.Fatal("daemon1 did not proactively close lingering secondary primary connection")
		}

		ctx2, cancel2 := context.WithCancel(context.Background())
		defer cancel2()
		d2Ready := make(chan struct{})
		d2Err := make(chan error, 1)
		start := time.Now()
		go func() {
			d2Err <- runDaemonWithOptions(
				ctx2,
				Config{DataDir: dataDir, IdleTimeout: 0},
				strings.NewReader(""), io.Discard, io.Discard,
				daemonOptions{OnReady: func(_ *Daemon) { close(d2Ready) }},
			)
		}()
		select {
		case <-d2Ready:
		case err := <-d2Err:
			t.Fatalf("daemon2 failed to bind primary with lingering clients: %v", err)
		case <-time.After(1800 * time.Millisecond):
			t.Fatalf("daemon2 timed out waiting for primary handoff after %v", time.Since(start))
		}

		cli2 := dialWithRetry(t, ctx2, primaryEP)
		defer cli2.Close()
		var st2 rpcv1.DaemonStatusResult
		if err := cli2.Call(ctx2, rpcv1.MethodDaemonStatus, nil, &st2); err != nil {
			t.Fatalf("daemon2 status: %v", err)
		}

		onEventMu.Lock()
		emit := emitFn
		onEventMu.Unlock()
		emit(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-linger-1"})
		select {
		case err := <-d1Err:
			if err != nil {
				t.Fatalf("daemon1 exit error: %v", err)
			}
		case <-time.After(4 * time.Second):
			t.Fatal("daemon1 did not exit after turn completed")
		}
		cancel2()
		<-d2Err
	})
}

func TestRoleToolsNoBotsServiceNoSQLiteWriter(t *testing.T) {
	t.Run("fresh_data_dir_file_only_never_opens_sqlite_writer_or_bots_svc", func(t *testing.T) {
		dataDir := t.TempDir()
		botFolder := filepath.Join(dataDir, "bots", "tools-bot")
		if err := os.MkdirAll(botFolder, 0o700); err != nil {
			t.Fatalf("mkdir bot folder: %v", err)
		}
		if err := home.WriteHome(botFolder, home.BotConfig{
			ID: "bot-tools-1", Slug: "tools-bot", Name: "Tools Bot", Agent: "codex",
		}, ""); err != nil {
			t.Fatalf("WriteHome: %v", err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		d, err := newDaemonWithOptions(
			ctx,
			Config{Stdio: true, DataDir: dataDir, Role: RoleTools, IdleTimeout: 0},
			slog.New(slog.NewTextHandler(io.Discard, nil)),
			cancel,
			daemonOptions{},
		)
		if err != nil {
			t.Fatalf("newDaemonWithOptions(RoleTools): %v", err)
		}
		defer d.Close()

		cli := attachTestIPCClient(t, ctx, d, nil)

		var st rpcv1.DaemonStatusResult
		if err := cli.Call(ctx, rpcv1.MethodDaemonStatus, nil, &st); err != nil {
			t.Fatalf("daemon.status: %v", err)
		}
		if st.Role != RoleTools {
			t.Fatalf("role = %q, want %q", st.Role, RoleTools)
		}

		if err := cli.Call(ctx, methodBotWidgetUpsert, map[string]any{
			"bot_id": "bot-tools-1", "id": "w-1", "title": "Widget", "openui_source": `root = Text("hi")`,
		}, nil); err != nil {
			t.Fatalf("bot.widget.upsert: %v", err)
		}
		if err := cli.Call(ctx, methodBotWidgetList, map[string]any{"bot_id": "bot-tools-1"}, nil); err != nil {
			t.Fatalf("bot.widget.list: %v", err)
		}
		var createdCanvas map[string]any
		if err := cli.Call(ctx, rpcv1.MethodCanvasCreate, map[string]any{
			"bot_id": "bot-tools-1", "title": "Tools Canvas", "openui_source": `root = Text("canvas")`,
		}, &createdCanvas); err != nil {
			t.Fatalf("canvas.create: %v", err)
		}
		canvasID, _ := createdCanvas["id"].(string)
		if canvasID == "" {
			t.Fatalf("missing canvas id: %+v", createdCanvas)
		}
		if err := cli.Call(ctx, rpcv1.MethodWarehouseSave, map[string]any{
			"id": "tpl-tools-1", "name": "Tools Tpl", "openui_source": `root = Text("tpl")`,
		}, nil); err != nil {
			t.Fatalf("warehouse.save: %v", err)
		}
		if err := cli.Call(ctx, rpcv1.MethodBoardPin, map[string]any{
			"id": "board-tools-1", "title": "Tools Board", "openui_source": `root = Text("board")`,
		}, nil); err != nil {
			t.Fatalf("board.pin: %v", err)
		}
		startFalse := false
		if err := cli.Call(ctx, rpcv1.MethodFeedAttach, map[string]any{
			"id": "cpu", "canvas_id": canvasID, "bot_id": "bot-tools-1",
			"mode": home.FeedModePull, "command": []string{"echo", "{}"}, "start": &startFalse,
		}, nil); err != nil {
			t.Fatalf("feed.attach: %v", err)
		}
		if err := cli.Call(ctx, rpcv1.MethodFeedList, map[string]any{"bot_id": "bot-tools-1"}, nil); err != nil {
			t.Fatalf("feed.list: %v", err)
		}
		var reloadRes rpcv1.DaemonReloadConfigResult
		if err := cli.Call(ctx, rpcv1.MethodDaemonReloadConfig, nil, &reloadRes); err != nil {
			t.Fatalf("daemon.reload_config on RoleTools: %v", err)
		}
		if !reloadRes.OK {
			t.Fatalf("expected reload OK on RoleTools, got %+v", reloadRes)
		}

		for _, deniedMethod := range []string{methodBotUIPromptList, methodBotSecretSubmit, rpcv1.MethodChatSessionList} {
			err := cli.Call(ctx, deniedMethod, map[string]any{}, nil)
			assertRPCErrorCode(t, err, rpcv1.CodeMethodNotFound)
		}

		if d.botsSvc != nil || d.db != nil || d.lazyDB != nil || d.roDB != nil {
			t.Fatalf(
				"RoleTools must never instantiate botsSvc or open SQLite handles when DB absent: bots=%v db=%v lazy=%v ro=%v",
				d.botsSvc != nil, d.db != nil, d.lazyDB != nil, d.roDB != nil,
			)
		}
		if _, err := os.Stat(filepath.Join(dataDir, defaultDBFilename)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("RoleTools must not create automation.db; stat err=%v", err)
		}
		if _, err := d.ensureBotsService(ctx); err == nil {
			t.Fatal("ensureBotsService must fail in RoleTools")
		}
		d.svcMu.Lock()
		_, werr := d.ensureLazyDBLocked(ctx)
		d.svcMu.Unlock()
		if werr == nil {
			t.Fatal("ensureLazyDBLocked must fail in RoleTools")
		}
	})

	t.Run("existing_db_reads_readonly_only_without_writer_or_bots_svc", func(t *testing.T) {
		dataDir := t.TempDir()
		rtCtx, rtCancel := context.WithCancel(context.Background())
		rtD, err := newDaemonWithOptions(
			rtCtx,
			Config{Stdio: true, DataDir: dataDir, Role: RoleRuntime, IdleTimeout: 0},
			slog.New(slog.NewTextHandler(io.Discard, nil)),
			rtCancel,
			daemonOptions{},
		)
		if err != nil {
			t.Fatalf("newDaemonWithOptions(RoleRuntime): %v", err)
		}
		rtCli := attachTestIPCClient(t, rtCtx, rtD, nil)
		var botRec rpcv1.BotRecord
		if err := rtCli.Call(rtCtx, rpcv1.MethodBotCreate, map[string]any{
			"slug": "sqlite-bot", "name": "SQLite Bot", "agent": "codex",
		}, &botRec); err != nil {
			t.Fatalf("bot.create: %v", err)
		}
		rtCancel()
		rtD.Close()

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		toolsD, err := newDaemonWithOptions(
			ctx,
			Config{Stdio: true, DataDir: dataDir, Role: RoleTools, IdleTimeout: 0},
			slog.New(slog.NewTextHandler(io.Discard, nil)),
			cancel,
			daemonOptions{},
		)
		if err != nil {
			t.Fatalf("newDaemonWithOptions(RoleTools): %v", err)
		}
		defer toolsD.Close()

		toolsCli := attachTestIPCClient(t, ctx, toolsD, nil)
		var canvasOut map[string]any
		if err := toolsCli.Call(ctx, rpcv1.MethodCanvasCreate, map[string]any{
			"bot_id": botRec.ID, "title": "RO Canvas", "openui_source": `root = Text("ok")`,
		}, &canvasOut); err != nil {
			t.Fatalf("RoleTools canvas.create with SQLite bot: %v", err)
		}
		canvasID, _ := canvasOut["id"].(string)
		startFalse := false
		if err := toolsCli.Call(ctx, rpcv1.MethodFeedAttach, map[string]any{
			"id": "mem", "canvas_id": canvasID, "bot_id": botRec.ID,
			"mode": home.FeedModePull, "command": []string{"echo", "{}"}, "start": &startFalse,
		}, nil); err != nil {
			t.Fatalf("RoleTools feed.attach with SQLite bot: %v", err)
		}

		if toolsD.botsSvc != nil || toolsD.db != nil || toolsD.lazyDB != nil {
			t.Fatalf("RoleTools must not open botsSvc or SQLite writer: bots=%v db=%v lazy=%v",
				toolsD.botsSvc != nil, toolsD.db != nil, toolsD.lazyDB != nil)
		}
		if toolsD.roDB == nil {
			t.Fatal("expected RoleTools to use read-only SQLite pool when automation.db exists")
		}
		var queryOnly int
		if err := toolsD.roDB.QueryRowContext(ctx, "PRAGMA query_only;").Scan(&queryOnly); err != nil || queryOnly != 1 {
			t.Fatalf("RoleTools roDB query_only = (%d, %v), want 1", queryOnly, err)
		}
	})
}

func TestRoleRuntimeSplitAndControlForwarding(t *testing.T) {
	t.Run("no_duplicate_stateless_tools_methods", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rtD, err := newDaemonWithOptions(
			ctx,
			Config{Stdio: true, DataDir: t.TempDir(), Role: RoleRuntime, IdleTimeout: 0},
			slog.New(slog.NewTextHandler(io.Discard, nil)),
			cancel,
			daemonOptions{},
		)
		if err != nil {
			t.Fatalf("newDaemonWithOptions(RoleRuntime): %v", err)
		}
		defer rtD.Close()

		cli := attachTestIPCClient(t, ctx, rtD, nil)
		for _, toolsOnly := range []string{
			rpcv1.MethodBoardList,
			rpcv1.MethodCanvasList,
			rpcv1.MethodWarehouseList,
			methodBotWidgetList,
			methodBotTemplateList,
			rpcv1.MethodFeedList,
		} {
			err := cli.Call(ctx, toolsOnly, map[string]any{}, nil)
			assertRPCErrorCode(t, err, rpcv1.CodeMethodNotFound)
		}
		if err := cli.Call(ctx, methodBotUIPromptList, map[string]any{}, nil); err != nil {
			t.Fatalf("RoleRuntime must keep stateful bot.ui_prompt.list: %v", err)
		}
		if err := cli.Call(ctx, methodBotSecretSubmit, map[string]any{
			"session_id": "s-sec-1", "key": "api_key", "value": "secret-val", "scope": string(control.SecretScopeSession),
		}, nil); err != nil {
			t.Fatalf("RoleRuntime must keep stateful bot.secret.submit: %v", err)
		}

		allCtx, allCancel := context.WithCancel(context.Background())
		defer allCancel()
		allD, err := newDaemonWithOptions(
			allCtx,
			Config{Stdio: true, DataDir: t.TempDir(), Role: RoleAll, IdleTimeout: 0},
			slog.New(slog.NewTextHandler(io.Discard, nil)),
			allCancel,
			daemonOptions{},
		)
		if err != nil {
			t.Fatalf("newDaemonWithOptions(RoleAll): %v", err)
		}
		defer allD.Close()
		allCli := attachTestIPCClient(t, allCtx, allD, nil)
		for _, m := range []string{
			rpcv1.MethodBoardList,
			rpcv1.MethodWarehouseList,
			methodBotUIPromptList,
			rpcv1.MethodFeedList,
		} {
			if err := allCli.Call(allCtx, m, map[string]any{}, nil); err != nil {
				t.Fatalf("RoleAll must preserve %s: %v", m, err)
			}
		}
	})

	t.Run("control_execute_forwards_to_tools_lease", func(t *testing.T) {
		dataDir := t.TempDir()
		toolsCtx, toolsCancel := context.WithCancel(context.Background())
		defer toolsCancel()

		var toolsDaemon *Daemon
		toolsReady := make(chan struct{})
		toolsErr := make(chan error, 1)
		go func() {
			toolsErr <- runDaemonWithOptions(
				toolsCtx,
				Config{DataDir: dataDir, Role: RoleTools, IdleTimeout: 0},
				strings.NewReader(""), io.Discard, io.Discard,
				daemonOptions{OnReady: func(d *Daemon) {
					toolsDaemon = d
					close(toolsReady)
				}},
			)
		}()
		<-toolsReady

		toolsEP, err := ipc.NamedEndpoint(dataDir, "tools")
		if err != nil {
			t.Fatalf("NamedEndpoint(tools): %v", err)
		}
		var probeCli *ipc.Client
		dl := time.Now().Add(3 * time.Second)
		for time.Now().Before(dl) {
			probeCli, err = ipc.Dial(toolsCtx, toolsEP, ipc.ClientConfig{})
			if err == nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if err != nil {
			t.Fatalf("dial tools daemon: %v", err)
		}
		defer probeCli.Close()
		if _, err := probeCli.Hello(toolsCtx, "tools-probe", "0.1"); err != nil {
			t.Fatalf("tools daemon Hello: %v", err)
		}
		waitUntil(t, 2*time.Second, "tools lease written", func() bool {
			return len(ipc.ListLiveHostLeases(dataDir, "tools")) > 0
		})

		rtCtx, rtCancel := context.WithCancel(context.Background())
		defer rtCancel()
		rtD, err := newDaemonWithOptions(
			rtCtx,
			Config{Stdio: true, DataDir: dataDir, Role: RoleRuntime, IdleTimeout: 0},
			slog.New(slog.NewTextHandler(io.Discard, nil)),
			rtCancel,
			daemonOptions{},
		)
		if err != nil {
			t.Fatalf("newDaemonWithOptions(RoleRuntime): %v", err)
		}
		defer rtD.Close()

		rtCli := attachTestIPCClient(t, rtCtx, rtD, nil)
		var botRec rpcv1.BotRecord
		if err := rtCli.Call(rtCtx, rpcv1.MethodBotCreate, map[string]any{
			"slug": "split-bot", "name": "Split Bot", "agent": "codex",
		}, &botRec); err != nil {
			t.Fatalf("bot.create on RoleRuntime: %v", err)
		}

		var pinRes map[string]any
		if err := rtCli.Call(rtCtx, rpcv1.MethodControlExecute, controlExecuteParams{
			Operation: "board.pin",
			Preset:    string(controlspec.PresetBot),
			BotID:     botRec.ID,
			Arguments: map[string]any{
				"id": "board-split-1", "title": "Split Board", "openui_source": `root = Text("forwarded")`,
			},
		}, &pinRes); err != nil {
			t.Fatalf("RoleRuntime control.execute(board.pin) forward: %v", err)
		}
		if pinRes["id"] != "board-split-1" {
			t.Fatalf("unexpected forwarded board.pin result: %+v", pinRes)
		}

		var listRes struct {
			Boards []home.BoardRecord `json:"boards"`
		}
		if err := rtCli.Call(rtCtx, rpcv1.MethodControlExecute, controlExecuteParams{
			Operation: "board.list",
			Preset:    string(controlspec.PresetBot),
			BotID:     botRec.ID,
		}, &listRes); err != nil {
			t.Fatalf("RoleRuntime control.execute(board.list) forward: %v", err)
		}
		if len(listRes.Boards) != 1 || listRes.Boards[0].ID != "board-split-1" {
			t.Fatalf("expected forwarded board-split-1, got %+v", listRes.Boards)
		}
		if toolsDaemon.botsSvc != nil || toolsDaemon.db != nil || toolsDaemon.lazyDB != nil {
			t.Fatalf("RoleTools must remain free of botsSvc and SQLite writer after forwarded ops")
		}

		rtD.Close()
		toolsCancel()
		<-toolsErr
	})

	t.Run("proxied_control_auth_and_loop_guard", func(t *testing.T) {
		ctx, d := newWiringTestDaemon(t)
		cli := attachTestIPCClient(t, ctx, d, nil)

		if err := cli.Call(ctx, rpcv1.MethodDaemonSelfControlSet, map[string]any{
			"plugin_enabled": true,
		}, nil); err != nil {
			t.Fatalf("self_control.set: %v", err)
		}
		if err := cli.Call(ctx, rpcv1.MethodDaemonSetEdgeGateway, rpcv1.DaemonSetEdgeGatewayParams{
			EdgeGatewayConfig: rpcv1.EdgeGatewayConfig{
				Enabled:        true,
				MCPURL:         "http://127.0.0.1:49111/ade/mcp",
				ProxyAuthToken: "edge-proxy-secret",
			},
		}, nil); err != nil {
			t.Fatalf("daemon.set_edge_gateway: %v", err)
		}

		var okRes map[string]any
		if err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
			Operation:      "board.list",
			Preset:         string(controlspec.PresetPlugin),
			ProxiedBy:      "edge",
			ProxyAuthToken: "edge-proxy-secret",
			TokenID:        "tok-edge-1",
			ForwardDepth:   1,
		}, &okRes); err != nil {
			t.Fatalf("verified edge proxy control.execute failed: %v", err)
		}

		err := cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
			Operation:      "board.list",
			Preset:         string(controlspec.PresetChatAgent),
			ProxiedBy:      "edge",
			ProxyAuthToken: "wrong-secret",
		}, nil)
		assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)

		err = cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
			Operation: "board.list",
			Preset:    string(controlspec.PresetChatAgent),
			ProxiedBy: "unknown-proxy",
		}, nil)
		assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)

		err = cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
			Operation:      "board.list",
			Preset:         string(controlspec.PresetChatAgent),
			ProxiedBy:      "edge",
			ProxyAuthToken: "edge-proxy-secret",
			ForwardDepth:   2,
		}, nil)
		assertRPCErrorCode(t, err, rpcv1.CodeOperationConflict)

		err = cli.Call(ctx, rpcv1.MethodControlExecute, controlExecuteParams{
			Operation:      "approval.resolve",
			Preset:         string(controlspec.PresetTerminalCLI),
			Initiator:      string(policy.InitiatorPerson),
			ProxiedBy:      "edge",
			ProxyAuthToken: "edge-proxy-secret",
			Arguments:      map[string]any{"approval_id": "appr-1", "decision": "allow_once"},
		}, nil)
		assertRPCErrorCode(t, err, rpcv1.CodeCapabilityDenied)
	})
}

func TestDaemonReloadConfigReloadsSettingsAndInvokesHooks(t *testing.T) {
	dataDir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	fs, err := config.NewFileStore(dataDir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	initial := config.DefaultSettings()
	initial.AgentSelfControlPluginEnabled = false
	initial.AgentSelfControlExternalClients = false
	initial.BotsAutoApproveUIActions = false
	if err := fs.Save(ctx, initial); err != nil {
		t.Fatalf("Save initial settings: %v", err)
	}

	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: dataDir, IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()

	var hookDirs []string
	d.RegisterReloadConfigHook(func(dir string) (string, int, error) {
		hookDirs = append(hookDirs, "acp:"+dir)
		return "acp-registry", 4, nil
	})
	d.RegisterReloadConfigHook(func(dir string) (string, int, error) {
		hookDirs = append(hookDirs, "home:"+dir)
		return "bots-home", 2, nil
	})

	updated := initial
	updated.AgentSelfControlPluginEnabled = true
	updated.AgentSelfControlExternalClients = true
	updated.BotsAutoApproveUIActions = true
	if err := fs.Save(ctx, updated); err != nil {
		t.Fatalf("Save updated settings: %v", err)
	}

	cli := attachTestIPCClient(t, ctx, d, nil)
	var res rpcv1.DaemonReloadConfigResult
	if err := cli.Call(ctx, rpcv1.MethodDaemonReloadConfig, rpcv1.DaemonReloadConfigParams{
		Reason: "settings-updated",
	}, &res); err != nil {
		t.Fatalf("daemon.reload_config: %v", err)
	}
	if !res.OK || !res.PluginEnabled || !res.ExternalClientsEnabled || !res.BotsAutoApproveUI {
		t.Fatalf("unexpected reload result: %+v", res)
	}
	if res.SystemSkillsSynced < 1 {
		t.Fatalf("expected system skills synced >= 1, got %d", res.SystemSkillsSynced)
	}
	if len(res.Hooks) != 2 || res.Hooks[0].Name != "acp-registry" || res.Hooks[0].Count != 4 ||
		res.Hooks[1].Name != "bots-home" || res.Hooks[1].Count != 2 {
		t.Fatalf("unexpected hook results: %+v", res.Hooks)
	}
	if len(hookDirs) != 2 || hookDirs[0] != "acp:"+dataDir || hookDirs[1] != "home:"+dataDir {
		t.Fatalf("unexpected hook dirs: %+v", hookDirs)
	}
	pluginOn, extOn := d.mcpSrv.Policy()
	if !pluginOn || !extOn || !d.autoApproveUI.Load() {
		t.Fatalf("live daemon policy not refreshed: plugin=%v ext=%v autoApprove=%v", pluginOn, extOn, d.autoApproveUI.Load())
	}

	d.RegisterReloadConfigHook(func(_ string) (string, int, error) {
		return "broken-overlay", 0, errors.New("bad yaml")
	})
	var errRes rpcv1.DaemonReloadConfigResult
	if err := cli.Call(ctx, rpcv1.MethodDaemonReloadConfig, nil, &errRes); err != nil {
		t.Fatalf("daemon.reload_config with failing hook: %v", err)
	}
	if errRes.OK || len(errRes.Errors) != 1 || len(errRes.Hooks) != 3 {
		t.Fatalf("expected OK=false with 1 error and 3 hooks, got %+v", errRes)
	}
}

func TestDaemonDeclarativeOverlayStartupAndReload(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	t.Cleanup(func() {
		_, _ = acp.SetOverlayDir("")
		_ = home.SetOverlayDataDir("")
	})

	dataDir := t.TempDir()
	acpDir := filepath.Join(dataDir, "plugins", "acp.d")
	whDir := filepath.Join(dataDir, "plugins", "warehouse")
	openUIDir := filepath.Join(dataDir, "plugins", "openui")
	for _, dir := range []string{acpDir, whDir, openUIDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("MkdirAll %s: %v", dir, err)
		}
	}

	acpFile := filepath.Join(acpDir, "stageb.json")
	writeACP := func(cmdName string) {
		raw := `{"agent":"stageb-cli","command":"` + cmdName + `","base_args":["--acp"],` +
			`"model_discovery":"session","instructions":{"strategy":"session-meta","target":"systemPrompt"}}`
		if err := os.WriteFile(acpFile, []byte(raw), 0o600); err != nil {
			t.Fatalf("WriteFile acp: %v", err)
		}
	}
	whFile := filepath.Join(whDir, "stageb.json")
	writeWH := func(id, name string) {
		raw := `{"id":"` + id + `","name":"` + name + `","description":"Stage B overlay","openui_source":"root = Stack([TextContent(\"ok\")])"}`
		if err := os.WriteFile(whFile, []byte(raw), 0o600); err != nil {
			t.Fatalf("WriteFile warehouse: %v", err)
		}
	}
	guideFile := filepath.Join(openUIDir, "openui_guide.md")
	writeGuide := func(marker string) {
		if err := os.WriteFile(guideFile, []byte("# OpenUI Guide\n"+marker+"\n"), 0o600); err != nil {
			t.Fatalf("WriteFile guide: %v", err)
		}
	}

	writeACP("stageb-v1")
	writeWH("stageb-wh-v1", "StageB Board v1")
	writeGuide("STAGEB_GUIDE_V1")

	d, err := newDaemonWithOptions(
		ctx,
		Config{Stdio: true, DataDir: dataDir, IdleTimeout: 0},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		cancel,
		daemonOptions{},
	)
	if err != nil {
		t.Fatalf("newDaemonWithOptions: %v", err)
	}
	defer d.Close()
	d.initDeclarativeOverlays()

	spec, ok := acp.LookupSpec("stageb-cli")
	if !ok || spec.Command != "stageb-v1" {
		t.Fatalf("startup ACP overlay missing: ok=%v spec=%+v", ok, spec)
	}
	if !strings.Contains(home.OpenUIGuide(), "STAGEB_GUIDE_V1") {
		t.Fatalf("startup OpenUI guide overlay missing: %q", home.OpenUIGuide())
	}
	hasWH := func(id string) bool {
		for _, tpl := range home.BuiltinWarehouseTemplates() {
			if tpl.ID == id {
				return true
			}
		}
		return false
	}
	if !hasWH("stageb-wh-v1") {
		t.Fatal("startup warehouse overlay stageb-wh-v1 missing")
	}

	writeACP("stageb-v2")
	writeWH("stageb-wh-v2", "StageB Board v2")
	writeGuide("STAGEB_GUIDE_V2")

	cli := attachTestIPCClient(t, ctx, d, nil)
	var res rpcv1.DaemonReloadConfigResult
	if err := cli.Call(ctx, rpcv1.MethodDaemonReloadConfig, rpcv1.DaemonReloadConfigParams{
		Reason: "plugins-updated",
	}, &res); err != nil {
		t.Fatalf("daemon.reload_config: %v", err)
	}
	if !res.OK || len(res.Hooks) < 2 {
		t.Fatalf("unexpected reload result: %+v", res)
	}
	spec2, ok := acp.LookupSpec("stageb-cli")
	if !ok || spec2.Command != "stageb-v2" {
		t.Fatalf("live reloaded ACP overlay mismatch: ok=%v spec=%+v", ok, spec2)
	}
	if !strings.Contains(home.OpenUIGuide(), "STAGEB_GUIDE_V2") {
		t.Fatalf("live reloaded OpenUI guide missing: %q", home.OpenUIGuide())
	}
	if !hasWH("stageb-wh-v2") {
		t.Fatal("live reloaded warehouse overlay stageb-wh-v2 missing")
	}
}

func TestSQLiteInspectAndQueryRORPC(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "sample.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE runs (id INTEGER PRIMARY KEY, loss REAL); INSERT INTO runs VALUES (1, 0.9), (2, 0.4);`); err != nil {
		_ = db.Close()
		t.Fatalf("seed db: %v", err)
	}
	_ = db.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d, err := newDaemon(Config{DataDir: dir}, slog.New(slog.NewTextHandler(io.Discard, nil)), cancel)
	if err != nil {
		t.Fatalf("newDaemon: %v", err)
	}
	defer d.Close()

	cli := attachTestIPCClient(t, ctx, d, nil)
	var inspectRes rpcv1.SQLiteInspectResult
	if err := cli.Call(ctx, rpcv1.MethodSQLiteInspect, rpcv1.SQLiteInspectParams{
		Path:  dbPath,
		Table: "runs",
		Limit: 1,
	}, &inspectRes); err != nil {
		t.Fatalf("sqlite.inspect: %v", err)
	}
	if inspectRes.ActiveTable != "runs" || inspectRes.Data == nil || len(inspectRes.Data.Rows) != 1 || !inspectRes.Data.Truncated {
		t.Fatalf("unexpected inspect result: %+v", inspectRes)
	}

	var queryRes rpcv1.SQLiteQueryROResult
	if err := cli.Call(ctx, rpcv1.MethodSQLiteQueryRO, rpcv1.SQLiteQueryROParams{
		Path:    dbPath,
		Query:   "SELECT id, loss FROM runs ORDER BY id ASC",
		MaxRows: 10,
	}, &queryRes); err != nil {
		t.Fatalf("sqlite.query_ro: %v", err)
	}
	if queryRes.RowCount != 2 || len(queryRes.Columns) != 2 {
		t.Fatalf("unexpected query_ro result: %+v", queryRes)
	}
	if err := cli.Call(ctx, rpcv1.MethodSQLiteQueryRO, rpcv1.SQLiteQueryROParams{
		Path:  dbPath,
		Query: "DELETE FROM runs",
	}, &queryRes); err == nil {
		t.Fatal("expected sqlite.query_ro write query to fail")
	}
}

type fakeWatchdogProc struct {
	pid    int
	alive  bool
	killed bool
}

func (p *fakeWatchdogProc) PID() int    { return p.pid }
func (p *fakeWatchdogProc) Alive() bool { return p.alive }
func (p *fakeWatchdogProc) Kill() error { p.killed = true; p.alive = false; return nil }

func TestHotSwapWatchdogSuccessRollbackAndPreflight(t *testing.T) {
	ctx := context.Background()

	t.Run("success_waits_idle_swaps_plugin_and_verifies_feishu", func(t *testing.T) {
		dir := t.TempDir()
		srcPlugin := filepath.Join(dir, "feishu-new.exe")
		targetPlugin := filepath.Join(dir, "plugins", "feishu.exe")
		newDaemon := filepath.Join(dir, "versions", "v2", "neowarpd.exe")
		statusPath := filepath.Join(dir, "watchdog.json")
		if err := os.MkdirAll(filepath.Dir(targetPlugin), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(newDaemon), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(srcPlugin, []byte("NEW-FEISHU-BIN"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(targetPlugin, []byte("OLD-FEISHU-BIN"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(newDaemon, []byte("NEW-DAEMON-BIN"), 0o755); err != nil {
			t.Fatal(err)
		}
		newDaemonHash, _ := sxs.FileSHA256(newDaemon)

		now := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
		curVer := "v1"
		liveHash := "old-hash"
		busyTicks := 2
		feishuState := "connected"
		var drained bool
		var spawnedExe string

		ops := watchdogOps{
			now: func() time.Time { return now },
			sleep: func(_ context.Context, d time.Duration) error {
				now = now.Add(d)
				return nil
			},
			checkDaemonBin: func(context.Context, string, string) error { return nil },
			checkPluginBin: func(context.Context, string) error { return nil },
			queryStatus: func(context.Context) (rpcv1.DaemonStatusResult, error) {
				turns := 0
				if !drained && busyTicks > 0 {
					turns = 1
					busyTicks--
				}
				return rpcv1.DaemonStatusResult{
					BinaryHash:      liveHash,
					ActiveChatTurns: turns,
				}, nil
			},
			listChannels: func(context.Context) ([]rpcv1.ChannelSummary, error) {
				return []rpcv1.ChannelSummary{{ID: "feishu", State: feishuState}}, nil
			},
			drainDaemon: func(context.Context, bool) (rpcv1.DaemonDrainResult, error) {
				drained = true
				feishuState = "disconnected"
				return rpcv1.DaemonDrainResult{DrainedCleanly: true}, nil
			},
			spawnDaemon: func(_ context.Context, exe string) (watchdogSpawnedProc, error) {
				spawnedExe = exe
				liveHash = newDaemonHash
				feishuState = "connected"
				return &fakeWatchdogProc{pid: 2222, alive: true}, nil
			},
			switchSXSVersion: func(_ string, ver string) error {
				curVer = ver
				return nil
			},
			readCurrentSXS: func(string) (sxs.CurrentPointer, error) {
				return sxs.CurrentPointer{Version: curVer}, nil
			},
			fileSHA256:        sxs.FileSHA256,
			swapFileWithPrev:  swapRunningBinaryWithBackup,
			restoreBackupFile: restoreRunningBinaryFromBackup,
		}

		plan := HotSwapWatchdogPlan{
			AppRoot:         dir,
			DataDir:         dir,
			NewVersion:      "v2",
			NewDaemonExe:    newDaemon,
			NewDaemonSHA256: newDaemonHash,
			PluginSwaps: []WatchdogPluginSwap{{
				ChannelID: "feishu",
				SourceExe: srcPlugin,
				TargetExe: targetPlugin,
			}},
			RequireChannels:   []string{"feishu"},
			InitialDelayMs:    100,
			IdleWaitTimeoutMs: 5000,
			HealthTimeoutMs:   5000,
			StabilityDwellMs:  200,
			PollIntervalMs:    50,
			StatusPath:        statusPath,
		}

		st, err := runHotSwapWatchdog(ctx, plan, ops)
		if err != nil {
			t.Fatalf("runHotSwapWatchdog: %v (status=%+v)", err, st)
		}
		if st.Phase != "succeeded" || st.RolledBack || curVer != "v2" || spawnedExe != newDaemon ||
			st.ChannelStates["feishu"] != "connected" || st.ObservedDaemonHash != newDaemonHash {
			t.Fatalf("unexpected success state: st=%+v curVer=%q spawned=%q", st, curVer, spawnedExe)
		}
		gotPlugin, _ := os.ReadFile(targetPlugin)
		if string(gotPlugin) != "NEW-FEISHU-BIN" {
			t.Fatalf("installed plugin bytes = %q, want NEW-FEISHU-BIN", string(gotPlugin))
		}
		rawStatus, err := os.ReadFile(statusPath)
		if err != nil || !strings.Contains(string(rawStatus), `"phase": "succeeded"`) {
			t.Fatalf("persisted watchdog status mismatch: err=%v body=%s", err, string(rawStatus))
		}
	})

	t.Run("rolls_back_when_feishu_fails_to_connect", func(t *testing.T) {
		dir := t.TempDir()
		srcPlugin := filepath.Join(dir, "feishu-bad.exe")
		targetPlugin := filepath.Join(dir, "plugins", "feishu.exe")
		newDaemon := filepath.Join(dir, "versions", "v2", "neowarpd.exe")
		statusPath := filepath.Join(dir, "watchdog-rb.json")
		_ = os.MkdirAll(filepath.Dir(targetPlugin), 0o755)
		_ = os.MkdirAll(filepath.Dir(newDaemon), 0o755)
		_ = os.WriteFile(srcPlugin, []byte("BAD-FEISHU-BIN"), 0o755)
		_ = os.WriteFile(targetPlugin, []byte("GOOD-OLD-FEISHU"), 0o755)
		_ = os.WriteFile(newDaemon, []byte("NEW-DAEMON-BIN"), 0o755)
		newDaemonHash, _ := sxs.FileSHA256(newDaemon)

		now := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
		curVer := "v1"
		liveHash := "old-hash-v1"
		feishuState := "connected"
		var newProc *fakeWatchdogProc
		var spawnedExes []string

		ops := watchdogOps{
			now: func() time.Time { return now },
			sleep: func(_ context.Context, d time.Duration) error {
				now = now.Add(d)
				return nil
			},
			checkDaemonBin: func(context.Context, string, string) error { return nil },
			checkPluginBin: func(context.Context, string) error { return nil },
			queryStatus: func(context.Context) (rpcv1.DaemonStatusResult, error) {
				return rpcv1.DaemonStatusResult{BinaryHash: liveHash}, nil
			},
			listChannels: func(context.Context) ([]rpcv1.ChannelSummary, error) {
				return []rpcv1.ChannelSummary{{ID: "feishu", State: feishuState}}, nil
			},
			drainDaemon: func(context.Context, bool) (rpcv1.DaemonDrainResult, error) {
				return rpcv1.DaemonDrainResult{DrainedCleanly: true}, nil
			},
			spawnDaemon: func(_ context.Context, exe string) (watchdogSpawnedProc, error) {
				spawnedExes = append(spawnedExes, exe)
				if exe == newDaemon {
					liveHash = newDaemonHash
					feishuState = "error"
					newProc = &fakeWatchdogProc{pid: 3333, alive: true}
					return newProc, nil
				}
				liveHash = "old-hash-v1"
				feishuState = "connected"
				return &fakeWatchdogProc{pid: 4444, alive: true}, nil
			},
			switchSXSVersion: func(_ string, ver string) error {
				curVer = ver
				return nil
			},
			readCurrentSXS: func(string) (sxs.CurrentPointer, error) {
				return sxs.CurrentPointer{Version: curVer}, nil
			},
			fileSHA256:        sxs.FileSHA256,
			swapFileWithPrev:  swapRunningBinaryWithBackup,
			restoreBackupFile: restoreRunningBinaryFromBackup,
		}

		plan := HotSwapWatchdogPlan{
			AppRoot:         dir,
			DataDir:         dir,
			NewVersion:      "v2",
			NewDaemonExe:    newDaemon,
			NewDaemonSHA256: newDaemonHash,
			PluginSwaps: []WatchdogPluginSwap{{
				ChannelID: "feishu",
				SourceExe: srcPlugin,
				TargetExe: targetPlugin,
			}},
			RequireChannels:  []string{"feishu"},
			HealthTimeoutMs:  200,
			StabilityDwellMs: 50,
			PollIntervalMs:   50,
			StatusPath:       statusPath,
		}

		st, err := runHotSwapWatchdog(ctx, plan, ops)
		if err == nil {
			t.Fatal("expected error when feishu failed to connect")
		}
		if st.Phase != "rolled_back" || !st.RolledBack || !st.RollbackOK || curVer != "v1" ||
			st.ChannelStates["feishu"] != "connected" || newProc == nil || !newProc.killed {
			t.Fatalf("unexpected rollback state: st=%+v curVer=%q spawned=%v newProc=%+v", st, curVer, spawnedExes, newProc)
		}
		gotPlugin, _ := os.ReadFile(targetPlugin)
		if string(gotPlugin) != "GOOD-OLD-FEISHU" {
			t.Fatalf("rolled back plugin bytes = %q, want GOOD-OLD-FEISHU", string(gotPlugin))
		}
	})

	t.Run("preflight_rejects_bad_binary_without_mutating_live", func(t *testing.T) {
		dir := t.TempDir()
		newDaemon := filepath.Join(dir, "neowarpd.exe")
		_ = os.WriteFile(newDaemon, []byte("BAD"), 0o755)
		swapped := false
		ops := watchdogOps{
			now: time.Now,
			checkDaemonBin: func(context.Context, string, string) error {
				return errors.New("daemon -check failed")
			},
			fileSHA256: sxs.FileSHA256,
			switchSXSVersion: func(string, string) error {
				swapped = true
				return nil
			},
		}
		st, err := runHotSwapWatchdog(ctx, HotSwapWatchdogPlan{
			AppRoot:      dir,
			NewVersion:   "v2",
			NewDaemonExe: newDaemon,
			StatusPath:   filepath.Join(dir, "pf.json"),
		}, ops)
		if err == nil || st.Phase != "failed" || swapped {
			t.Fatalf("preflight must fail cleanly without touching live: err=%v st=%+v swapped=%v", err, st, swapped)
		}
	})
}

func TestDaemonHotUpdateTriggerCLIAndReverseRPC(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var dStderr syncBuffer
	done := make(chan error, 1)
	go func() {
		done <- runDaemonWithOptions(ctx, Config{
			DataDir:     dir,
			IdleTimeout: 5 * time.Second,
			KeepAlive:   true,
		}, bytes.NewReader(nil), io.Discard, &dStderr, daemonOptions{})
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	ep, err := ipc.DefaultEndpoint(dir)
	if err != nil {
		t.Fatalf("DefaultEndpoint: %v", err)
	}
	probe := dialDaemonWithRetry(t, ctx, ep, &dStderr)
	_ = probe.Close()

	var outBuf, errBuf bytes.Buffer
	code := runCLI([]string{"hot-update", "trigger", "--data-dir", dir}, bytes.NewReader(nil), &outBuf, &errBuf)
	if code == 0 || !strings.Contains(errBuf.String(), "desktop") {
		t.Fatalf("expected desktop-unavailable error without registered desktop, code=%d stderr=%q stdout=%q",
			code, errBuf.String(), outBuf.String())
	}

	var gotParams rpcv1.DesktopHotSwapParams
	desktopCli, err := ipc.Dial(ctx, ep, ipc.ClientConfig{
		OnRequest: func(_ context.Context, method string, raw json.RawMessage) (any, error) {
			if method != rpcv1.MethodDesktopHotSwap {
				return nil, errors.New("unexpected method " + method)
			}
			if uerr := json.Unmarshal(raw, &gotParams); uerr != nil {
				return nil, uerr
			}
			return rpcv1.DesktopHotSwapResult{
				OK:            true,
				Triggered:     true,
				Scheduled:     true,
				DelayMs:       gotParams.DelayMs,
				ActiveVersion: "1.0.0",
				TargetVersion: "2.0.0",
				Message:       "hot-swap scheduled",
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("dial desktop client: %v", err)
	}
	defer func() { _ = desktopCli.Close() }()
	if err := desktopCli.Call(ctx, rpcv1.MethodDesktopRegister, map[string]any{
		"host_id":      "desktop-test",
		"capabilities": []string{"hot.swap"},
	}, nil); err != nil {
		t.Fatalf("desktop.register: %v", err)
	}

	outBuf.Reset()
	errBuf.Reset()
	code = runCLI(
		[]string{"hot-update", "trigger", "--data-dir", dir, "--delay-ms", "1500", "--force"},
		bytes.NewReader(nil),
		&outBuf,
		&errBuf,
	)
	if code != 0 {
		t.Fatalf("hot-update trigger exit=%d stderr=%s stdout=%s", code, errBuf.String(), outBuf.String())
	}
	if !gotParams.Force || gotParams.DelayMs != 1500 {
		t.Fatalf("forwarded params = %+v, want Force=true DelayMs=1500", gotParams)
	}
	var res rpcv1.DesktopHotSwapResult
	if err := json.Unmarshal(outBuf.Bytes(), &res); err != nil {
		t.Fatalf("unmarshal CLI output %q: %v", outBuf.String(), err)
	}
	if !res.OK || !res.Triggered || !res.Scheduled || res.TargetVersion != "2.0.0" {
		t.Fatalf("unexpected CLI result: %+v", res)
	}
}
