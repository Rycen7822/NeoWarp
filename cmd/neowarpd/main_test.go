package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/core/feeds"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/redact"
	"github.com/Rycen7822/NeoWarp/platform/store"
	"github.com/Rycen7822/NeoWarp/platform/store/migrations"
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

	sup := d.ensureFeedSupervisor()
	spec := home.FeedSpec{
		ID:         home.ScopedBoardKey("board-disc", "stat"),
		Slug:       "stat",
		Mode:       home.FeedModePull,
		Command:    []string{"cmd", "/c", "echo", "{}"},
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
