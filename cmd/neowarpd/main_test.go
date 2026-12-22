package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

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
