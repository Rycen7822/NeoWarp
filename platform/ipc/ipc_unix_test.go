//go:build !windows

package ipc

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUnixLongDataDirListenDialAndCleanup(t *testing.T) {
	base := t.TempDir()
	longSeg := strings.Repeat("x", 60)
	dataDir := filepath.Join(base, longSeg, longSeg, "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatalf("mkdir long dataDir: %v", err)
	}
	if len(dataDir) < 140 {
		t.Fatalf("expected dataDir >= 140 bytes, got %d (%q)", len(dataDir), dataDir)
	}

	lock, err := AcquireInstanceLock(dataDir)
	if err != nil {
		t.Fatalf("AcquireInstanceLock: %v", err)
	}
	defer func() { _ = lock.Release() }()
	if !strings.HasPrefix(lock.Name(), dataDir) {
		t.Fatalf("expected flock lockfile to remain in dataDir, got %q", lock.Name())
	}

	ep, err := DefaultEndpoint(dataDir)
	if err != nil {
		t.Fatalf("DefaultEndpoint: %v", err)
	}
	if len(ep.Address) > maxUnixSocketPathLen {
		t.Fatalf("expected mapped Unix socket <= %d bytes, got %d (%q)", maxUnixSocketPathLen, len(ep.Address), ep.Address)
	}

	ln, err := Listen(ep)
	if err != nil {
		t.Fatalf("Listen(%q): %v", ep.Address, err)
	}
	sockDir := filepath.Dir(ep.Address)
	if err := verifySecureUnixSocketDir(sockDir); err != nil {
		_ = ln.Close()
		t.Fatalf("verifySecureUnixSocketDir(%q): %v", sockDir, err)
	}

	srv := NewServer(ServerConfig{ServerName: "neowarpd-unix-long-test"})
	ctx, cancel := context.WithCancel(context.Background())
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- srv.Serve(ctx, ln)
	}()

	dialCtx, dialCancel := context.WithTimeout(ctx, 3*time.Second)
	defer dialCancel()
	cli, err := Dial(dialCtx, ep, ClientConfig{})
	if err != nil {
		cancel()
		t.Fatalf("Dial(%q): %v", ep.Address, err)
	}
	hello, err := cli.Hello(dialCtx, "unix-test", "1.0")
	if err != nil {
		_ = cli.Close()
		cancel()
		t.Fatalf("Hello: %v", err)
	}
	if hello.Server != "neowarpd-unix-long-test" {
		t.Fatalf("unexpected server name: %+v", hello)
	}
	_ = cli.Close()
	cancel()
	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatalf("Serve error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve did not exit on cancel")
	}

	if _, err := os.Lstat(ep.Address); !os.IsNotExist(err) {
		t.Fatalf("expected socket file %q removed on Close, lstat err=%v", ep.Address, err)
	}
}

func TestUnixSecureSocketDirRejectsSymlinkAndLooseMode(t *testing.T) {
	base := t.TempDir()
	realDir := filepath.Join(base, "real")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatalf("mkdir real: %v", err)
	}
	linkDir := filepath.Join(base, "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if err := ensureSecureUnixSocketDir(linkDir); err == nil {
		t.Fatalf("expected symlink socket dir %q to be rejected", linkDir)
	}

	looseDir := filepath.Join(base, "loose")
	if err := os.Mkdir(looseDir, 0o755); err != nil {
		t.Fatalf("mkdir loose: %v", err)
	}
	if err := os.Chmod(looseDir, 0o755); err != nil {
		t.Fatalf("chmod loose: %v", err)
	}
	if err := verifySecureUnixSocketDir(looseDir); err == nil {
		t.Fatalf("expected loose-mode (0755) socket dir %q to be rejected by verify", looseDir)
	}
}

func TestUnixListenerClosePreservesSuccessorSocket(t *testing.T) {
	ep, err := NamedEndpoint(t.TempDir(), "handoff-inode-guard")
	if err != nil {
		t.Fatalf("NamedEndpoint: %v", err)
	}
	ln1, err := Listen(ep)
	if err != nil {
		t.Fatalf("Listen 1: %v", err)
	}
	uln1 := ln1.(*unixListener)
	_ = uln1.Listener.Close()

	ln2, err := Listen(ep)
	if err != nil {
		t.Fatalf("Listen 2: %v", err)
	}
	defer func() { _ = ln2.Close() }()
	srv2 := NewServer(ServerConfig{ServerName: "srv2"})
	srv2Ctx, srv2Cancel := context.WithCancel(context.Background())
	defer srv2Cancel()
	go func() { _ = srv2.Serve(srv2Ctx, ln2) }()

	_ = uln1.Close()

	dialCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cli, err := Dial(dialCtx, ep, ClientConfig{})
	if err != nil {
		t.Fatalf("Dial successor after stale Close: %v", err)
	}
	defer func() { _ = cli.Close() }()
	hello, err := cli.Hello(dialCtx, "unix-handoff-test", "1.0")
	if err != nil || hello.Server != "srv2" {
		t.Fatalf("Hello successor = (%+v, %v), want srv2", hello, err)
	}
}
