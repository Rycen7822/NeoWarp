package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/runtime/agenthost"
)

func agentRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("go.mod not found above %s", dir)
		}
		dir = parent
	}
}

func TestNeowarpAgentVersionAndCheckFlags(t *testing.T) {
	t.Setenv("NEOWARP_ADE_ACTIVE_VERSION", "1.0.0-test-agent")

	var out, errBuf bytes.Buffer
	if code := runCLI([]string{"-version"}, &out, &errBuf); code != 0 {
		t.Fatalf("runCLI(-version) = %d, stderr=%q", code, errBuf.String())
	}
	if got := strings.TrimSpace(out.String()); got != "neowarp-agent 1.0.0-test-agent" {
		t.Fatalf("version output = %q", got)
	}

	out.Reset()
	errBuf.Reset()
	dataDir := t.TempDir()
	if code := runCLI([]string{"-check", "-data-dir", dataDir}, &out, &errBuf); code != 0 {
		t.Fatalf("runCLI(-check) = %d, stderr=%q", code, errBuf.String())
	}
	var rep checkReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("decode check JSON: %v (raw=%q)", err, out.String())
	}
	if !rep.OK || rep.Role != "agent" || rep.Version != "1.0.0-test-agent" ||
		rep.ProtocolVersion != agenthost.ProtocolVersion {
		t.Fatalf("unexpected check report: %+v", rep)
	}
	wantEP, err := ipc.NamedEndpoint(dataDir, "agent-"+rep.BinaryHash[:12])
	if err != nil {
		t.Fatalf("NamedEndpoint: %v", err)
	}
	if rep.EndpointAddr != wantEP.Address {
		t.Fatalf("expected hash-scoped agent-* endpoint %q, got %q", wantEP.Address, rep.EndpointAddr)
	}
}

func TestBuiltinAdapterFactoryProviders(t *testing.T) {
	for _, provider := range []string{"", "codex", "claude", "pi", "agui", "antigravity", "agy"} {
		adp, err := builtinAdapterFactory(provider)
		if err != nil || adp == nil {
			t.Fatalf("builtinAdapterFactory(%q) = (%v, %v)", provider, adp, err)
		}
	}
	if _, err := builtinAdapterFactory("definitely-not-a-provider"); err == nil {
		t.Fatal("expected error for unknown provider")
	}
}

func TestResolveVersionFromExeAndHashScopedEndpoint(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{`C:\Users\dev\AppData\Roaming\neowarp-ade\versions\2.1.0\neowarp-agent.exe`, "2.1.0"},
		{`/home/dev/.config/neowarp-ade/versions/0.9.5-alpha/neowarp-agent`, "0.9.5-alpha"},
		{`D:\dev\NeoWarp\neowarp-agent.exe`, ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := ipc.ResolveExecutableVersion(tc.in); got != tc.want {
			t.Errorf("ResolveExecutableVersion(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	ep, roleName, err := resolveHostEndpoint(hostConfig{}, t.TempDir(), "0123456789abcdef9999")
	if err != nil {
		t.Fatalf("resolveHostEndpoint: %v", err)
	}
	if roleName != "agent-0123456789ab" {
		t.Fatalf("roleName = %q, want agent-0123456789ab", roleName)
	}
	if ep.Address == "" {
		t.Fatal("empty endpoint address")
	}
}

func TestAgentHostDependencyIsolation(t *testing.T) {
	root := agentRepoRoot(t)
	cmd := exec.Command("go", "list", "-tags", "mygo_nowebview", "-deps", "./cmd/neowarp-agent")
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps ./cmd/neowarp-agent failed: %v\n%s", err, string(out))
	}

	forbiddenPrefixes := []string{
		"github.com/egoist/mygo",
		"github.com/Rycen7822/NeoWarp/desktop",
		"github.com/Rycen7822/NeoWarp/runtime/terminal",
		"modernc.org/sqlite",
		"github.com/Rycen7822/NeoWarp/platform/store",
		"github.com/Rycen7822/NeoWarp/core/bots/service",
		"github.com/Rycen7822/NeoWarp/core/feeds",
		"github.com/Rycen7822/NeoWarp/cmd/neowarpd",
	}
	forbiddenSubstrings := []string{"ghostty", "libghostty", "webview", "webkit"}

	for _, line := range strings.Split(string(out), "\n") {
		dep := strings.TrimSpace(line)
		if dep == "" {
			continue
		}
		for _, pref := range forbiddenPrefixes {
			if dep == pref || strings.HasPrefix(dep, pref+"/") {
				t.Errorf("cmd/neowarp-agent imports forbidden package %s (prefix %s)", dep, pref)
			}
		}
		low := strings.ToLower(dep)
		for _, sub := range forbiddenSubstrings {
			if strings.Contains(low, sub) {
				t.Errorf("cmd/neowarp-agent imports forbidden package %s (contains %s)", dep, sub)
			}
		}
	}
}

func TestAgentDeterministicBuildNoWebViewAndLiveSpawn(t *testing.T) {
	root := agentRepoRoot(t)
	tmp := t.TempDir()
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	bin1 := filepath.Join(tmp, "neowarp-agent-1"+ext)
	bin2 := filepath.Join(tmp, "neowarp-agent-2"+ext)

	buildOne := func(outPath string) string {
		cmd := exec.Command(
			"go", "build",
			"-trimpath",
			"-buildvcs=false",
			"-ldflags", "-s -w",
			"-tags", "mygo_nowebview",
			"-o", outPath,
			"./cmd/neowarp-agent",
		)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go build %s failed: %v\n%s", outPath, err, string(out))
		}
		f, err := os.Open(outPath)
		if err != nil {
			t.Fatalf("open %s: %v", outPath, err)
		}
		defer func() { _ = f.Close() }()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			t.Fatalf("hash %s: %v", outPath, err)
		}
		return hex.EncodeToString(h.Sum(nil))
	}

	h1 := buildOne(bin1)
	h2 := buildOne(bin2)
	if h1 != h2 {
		t.Fatalf("non-deterministic neowarp-agent build: sha1=%s sha2=%s", h1, h2)
	}

	if runtime.GOOS == "windows" {
		psScript := filepath.Join(root, "scripts", "ci", "check_no_webview.ps1")
		chk := exec.Command("powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", psScript, "-BinaryPath", bin1)
		if out, err := chk.CombinedOutput(); err != nil {
			t.Fatalf("check_no_webview.ps1 failed: %v\n%s", err, string(out))
		}
	}

	var stdout, stderr bytes.Buffer
	verCmd := exec.Command(bin1, "-version")
	verCmd.Stdout = &stdout
	verCmd.Stderr = &stderr
	if err := verCmd.Run(); err != nil || !strings.HasPrefix(stdout.String(), "neowarp-agent ") {
		t.Fatalf("-version failed: err=%v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
	}

	dataDir := t.TempDir()
	stdout.Reset()
	stderr.Reset()
	checkCmd := exec.Command(bin1, "-check", "-data-dir", dataDir)
	checkCmd.Stdout = &stdout
	checkCmd.Stderr = &stderr
	if err := checkCmd.Run(); err != nil {
		t.Fatalf("-check failed: err=%v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
	}
	var rep checkReport
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil || !rep.OK || rep.BinaryHash != h1 {
		t.Fatalf("unexpected -check output: rep=%+v wantHash=%s err=%v", rep, h1, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	mgr := agenthost.NewManager(agenthost.ManagerConfig{
		DataDir:      dataDir,
		BinaryPath:   bin1,
		IdleTimeout:  15 * time.Second,
		GraceTimeout: 15 * time.Second,
	})
	defer func() { _ = mgr.ShutdownAll(context.Background(), true) }()

	cli, err := mgr.EnsureConnected(ctx)
	if err != nil {
		t.Fatalf("Manager.EnsureConnected lazy spawn failed: %v", err)
	}
	if cli.BinaryHash() != h1 {
		t.Fatalf("connected host BinaryHash = %q, want %q", cli.BinaryHash(), h1)
	}
	st, err := cli.Status(ctx, "")
	if err != nil || !st.OK || st.ActiveSessions != 0 {
		t.Fatalf("Status = (%+v, %v)", st, err)
	}

	leases := ipc.ListLiveHostLeases(dataDir, "agent")
	if len(leases) != 1 || leases[0].BinaryHash != h1 {
		t.Fatalf("expected 1 live agent lease with hash %s, got %+v", h1, leases)
	}

	if err := mgr.ShutdownAll(ctx, false); err != nil {
		t.Fatalf("ShutdownAll: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(ipc.ListLiveHostLeases(dataDir, "agent")) == 0 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if remaining := ipc.ListLiveHostLeases(dataDir, "agent"); len(remaining) != 0 {
		t.Fatalf("expected live agent lease cleaned up after ShutdownAll, got %+v", remaining)
	}
}
