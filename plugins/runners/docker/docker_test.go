package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type recordedCall struct {
	Binary string
	Args   []string
	Env    []string
	Stdin  string
}

type fakeDockerExecutor struct {
	mu      sync.Mutex
	calls   []recordedCall
	handler func(ctx context.Context, spec CommandSpec) (CommandResult, error)
}

func (f *fakeDockerExecutor) Run(ctx context.Context, spec CommandSpec) (CommandResult, error) {
	var stdinText string
	if spec.Stdin != nil {
		b, _ := io.ReadAll(spec.Stdin)
		stdinText = string(b)
	}
	rec := recordedCall{
		Binary: spec.Binary,
		Args:   slices.Clone(spec.Args),
		Env:    slices.Clone(spec.Env),
		Stdin:  stdinText,
	}
	f.mu.Lock()
	f.calls = append(f.calls, rec)
	h := f.handler
	f.mu.Unlock()
	if h == nil {
		return CommandResult{ExitCode: 0}, nil
	}
	return h(ctx, spec)
}

func (f *fakeDockerExecutor) snapshotCalls() []recordedCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]recordedCall, len(f.calls))
	copy(out, f.calls)
	return out
}

func TestHelperCLIProcess(t *testing.T) {
	mode := os.Getenv("GO_WANT_DOCKER_TEST_HELPER")
	if mode == "" {
		return
	}
	switch mode {
	case "ok":
		_, _ = os.Stdout.WriteString("helper-stdout")
		_, _ = os.Stderr.WriteString("helper-stderr")
		os.Exit(0)
	case "exit7":
		_, _ = os.Stderr.WriteString("boom")
		os.Exit(7)
	case "sleep":
		time.Sleep(15 * time.Second)
		os.Exit(0)
	}
}

func TestManifestContract(t *testing.T) {
	raw, err := os.ReadFile("docker.json")
	if err != nil {
		t.Fatalf("read docker.json: %v", err)
	}
	var mf struct {
		ProtocolVersion int          `json:"protocol_version"`
		ID              string       `json:"id"`
		DisplayName     string       `json:"display_name"`
		SandboxTier     int          `json:"sandbox_tier"`
		Command         string       `json:"command"`
		Capabilities    Capabilities `json:"capabilities"`
		ConfigSchema    []struct {
			Key      string   `json:"key"`
			Type     string   `json:"type"`
			Enum     []string `json:"enum"`
			Default  any      `json:"default"`
			LabelKey string   `json:"label_key"`
		} `json:"config_schema"`
	}
	if err := json.Unmarshal(raw, &mf); err != nil {
		t.Fatalf("unmarshal docker.json: %v", err)
	}
	if mf.ProtocolVersion != 1 || mf.ID != "docker" || mf.DisplayName != "Docker Container Runner" || mf.SandboxTier != 3 {
		t.Fatalf("unexpected manifest identity: %+v", mf)
	}
	if mf.Command != "./factory-runners/neowarp-runner-docker.exe" {
		t.Fatalf("unexpected manifest command: %q", mf.Command)
	}
	if mf.Capabilities.PauseResume || !mf.Capabilities.NetworkPolicy || !mf.Capabilities.SecretLookup || mf.Capabilities.Snapshot {
		t.Fatalf("unexpected capabilities: %+v", mf.Capabilities)
	}
	seenKeys := make(map[string]bool)
	for _, field := range mf.ConfigSchema {
		seenKeys[field.Key] = true
		switch field.Type {
		case "string", "secret", "number", "bool":
		case "enum":
			if len(field.Enum) == 0 {
				t.Fatalf("enum field %q missing enum values", field.Key)
			}
		default:
			t.Fatalf("invalid config_schema field type %q for %q", field.Type, field.Key)
		}
	}
	for _, requiredKey := range []string{"default_image", "docker_binary", "docker_host", "memory_limit", "cpu_limit", "network_mode"} {
		if !seenKeys[requiredKey] {
			t.Fatalf("config_schema missing required key %q", requiredKey)
		}
	}
}

func TestInitializeFailClosedAndCompatible(t *testing.T) {
	ctx := context.Background()

	fakeOK := &fakeDockerExecutor{
		handler: func(_ context.Context, spec CommandSpec) (CommandResult, error) {
			_, _ = spec.Stdout.Write([]byte("27.3.1\n"))
			return CommandResult{ExitCode: 0}, nil
		},
	}
	runner := NewDockerRunner(fakeOK, nil)
	res := runner.Initialize(ctx, InitializeParams{
		ProtocolVersion: ProtocolVersion,
		Client:          "neowarp-plugin-factory",
		Settings: map[string]any{
			"docker_binary": "/custom/docker",
			"docker_host":   "unix:///tmp/custom.sock",
		},
	})
	if !res.Compatible || res.UpstreamVersion != "27.3.1" || res.SandboxTier != 3 || res.RunnerID != "docker" {
		t.Fatalf("expected compatible init result, got %+v", res)
	}
	if res.Capabilities.PauseResume || !res.Capabilities.NetworkPolicy || !res.Capabilities.SecretLookup || res.Capabilities.Snapshot {
		t.Fatalf("unexpected capabilities: %+v", res.Capabilities)
	}
	calls := fakeOK.snapshotCalls()
	if len(calls) != 1 || calls[0].Binary != "/custom/docker" || !slices.Contains(calls[0].Env, "DOCKER_HOST=unix:///tmp/custom.sock") {
		t.Fatalf("unexpected probe invocation: %+v", calls)
	}

	fakeOld := &fakeDockerExecutor{
		handler: func(_ context.Context, spec CommandSpec) (CommandResult, error) {
			_, _ = spec.Stdout.Write([]byte("19.03.15\n"))
			return CommandResult{ExitCode: 0}, nil
		},
	}
	oldRes := NewDockerRunner(fakeOld, nil).Initialize(ctx, InitializeParams{ProtocolVersion: 1})
	if oldRes.Compatible || !strings.Contains(oldRes.Message, "below minimum") {
		t.Fatalf("expected fail-closed for old docker version, got %+v", oldRes)
	}

	fakeDown := &fakeDockerExecutor{
		handler: func(_ context.Context, spec CommandSpec) (CommandResult, error) {
			_, _ = spec.Stderr.Write([]byte("Cannot connect to the Docker daemon"))
			return CommandResult{ExitCode: 1}, nil
		},
	}
	downRes := NewDockerRunner(fakeDown, nil).Initialize(ctx, InitializeParams{ProtocolVersion: 1})
	if downRes.Compatible || !strings.Contains(downRes.Message, "unreachable") {
		t.Fatalf("expected fail-closed for unreachable daemon, got %+v", downRes)
	}

	fakeMissing := &fakeDockerExecutor{
		handler: func(_ context.Context, _ CommandSpec) (CommandResult, error) {
			return CommandResult{ExitCode: -1}, errors.New("executable file not found")
		},
	}
	missingRes := NewDockerRunner(fakeMissing, nil).Initialize(ctx, InitializeParams{ProtocolVersion: 1})
	if missingRes.Compatible || !strings.Contains(missingRes.Message, "unreachable") {
		t.Fatalf("expected fail-closed for missing binary, got %+v", missingRes)
	}

	badProto := NewDockerRunner(fakeOK, nil).Initialize(ctx, InitializeParams{ProtocolVersion: 99})
	if badProto.Compatible || !strings.Contains(badProto.Message, "unsupported protocol_version") {
		t.Fatalf("expected fail-closed for bad protocol version, got %+v", badProto)
	}

	badHostNet := NewDockerRunner(fakeOK, nil).Initialize(ctx, InitializeParams{
		ProtocolVersion: 1,
		Settings:        map[string]any{"network_mode": "host"},
	})
	if badHostNet.Compatible || !strings.Contains(badHostNet.Message, "forbidden network_mode") {
		t.Fatalf("expected fail-closed for host network_mode, got %+v", badHostNet)
	}
}

func TestPrepareEnvNetworkIsolationHookAndMCPProxy(t *testing.T) {
	ctx := context.Background()
	workDir := t.TempDir()
	validToken := strings.Repeat("ab", 32)

	elfHook := filepath.Join(t.TempDir(), "neowarp-plugin-factory-linux")
	if err := os.WriteFile(elfHook, append([]byte{0x7f, 'E', 'L', 'F'}, []byte("stub")...), 0o700); err != nil {
		t.Fatalf("write fake elf hook: %v", err)
	}
	peHook := filepath.Join(t.TempDir(), "neowarp-plugin-factory.exe")
	if err := os.WriteFile(peHook, []byte("MZnot-linux-elf"), 0o700); err != nil {
		t.Fatalf("write fake pe hook: %v", err)
	}

	fake := &fakeDockerExecutor{
		handler: func(_ context.Context, spec CommandSpec) (CommandResult, error) {
			if len(spec.Args) > 0 && spec.Args[0] == "run" {
				_, _ = spec.Stdout.Write([]byte("cid-123456\n"))
			}
			return CommandResult{ExitCode: 0}, nil
		},
	}
	runner := NewDockerRunner(fake, nil)

	res, err := runner.PrepareEnv(ctx, PrepareEnvParams{
		EnvID:        "env-default",
		WorkspaceDir: workDir,
		ReadOnly:     true,
		Env: map[string]string{
			"SAFE_VAR":                "allowed",
			"GH_TOKEN":                "ghp_should_never_leak",
			"GITHUB_TOKEN":            "ghp_secret",
			"AWS_SECRET_ACCESS_KEY":   "aws_secret",
			"SSH_AUTH_SOCK":           "/tmp/ssh-agent.sock",
			"DOCKER_HOST":             "unix:///var/run/docker.sock",
			"GH_CONFIG_DIR":           "/home/user/.config/gh",
			"FACTORY_MCP_PROXY_URL":   "http://host.docker.internal:43123/mcp",
			"FACTORY_MCP_PROXY_TOKEN": validToken,
		},
		Config: map[string]any{
			"hook_binary_path": elfHook,
			"memory_limit":     "1g",
			"cpu_limit":        1.5,
		},
	})
	if err != nil {
		t.Fatalf("PrepareEnv default: %v", err)
	}
	if res.EnvID != "env-default" || res.WorkDir != "/workspace" || res.SandboxTier != 3 {
		t.Fatalf("unexpected PrepareEnv result: %+v", res)
	}

	calls := fake.snapshotCalls()
	if len(calls) != 1 {
		t.Fatalf("expected 1 docker run call, got %d", len(calls))
	}
	joined := strings.Join(calls[0].Args, " ")
	for _, want := range []string{
		"--network=none",
		"--cap-drop=ALL",
		"--security-opt=no-new-privileges:true",
		"--memory=1g",
		"--cpus=1.5",
		workDir + ":/workspace:ro",
		elfHook + ":/usr/local/bin/neowarp-plugin-factory:ro",
		"FACTORY_HOOK_BIN=/usr/local/bin/neowarp-plugin-factory",
		"FACTORY_MCP_PROXY_URL=http://host.docker.internal:43123/mcp",
		"FACTORY_MCP_PROXY_TOKEN=" + validToken,
		"SAFE_VAR=allowed",
		"GH_CONFIG_DIR=/nonexistent",
		"GIT_TERMINAL_PROMPT=0",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("docker run args missing %q in:\n%s", want, joined)
		}
	}
	for _, forbidden := range []string{
		"ghp_should_never_leak",
		"ghp_secret",
		"aws_secret",
		"SSH_AUTH_SOCK",
		"DOCKER_HOST=",
		"/home/user/.config/gh",
	} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("raw host credential %q leaked into docker run args:\n%s", forbidden, joined)
		}
	}

	_, err = runner.PrepareEnv(ctx, PrepareEnvParams{
		EnvID:         "env-empty-allowlist",
		WorkspaceDir:  workDir,
		NetworkPolicy: &NetworkPolicy{Mode: "allowlist"},
	})
	if err != nil {
		t.Fatalf("PrepareEnv empty allowlist: %v", err)
	}
	emptyAllowArgs := strings.Join(fake.snapshotCalls()[1].Args, " ")
	if !strings.Contains(emptyAllowArgs, "--network=none") {
		t.Fatalf("empty allowlist must fail-closed to --network=none: %s", emptyAllowArgs)
	}

	_, err = runner.PrepareEnv(ctx, PrepareEnvParams{
		EnvID:        "env-allowlist",
		WorkspaceDir: workDir,
		NetworkPolicy: &NetworkPolicy{
			Mode:         "allowlist",
			AllowDomains: []string{"api.github.com", "proxy.golang.org"},
			AllowCIDRs:   []string{"10.0.0.0/24"},
		},
	})
	if err != nil {
		t.Fatalf("PrepareEnv explicit allowlist: %v", err)
	}
	allowArgs := strings.Join(fake.snapshotCalls()[2].Args, " ")
	for _, want := range []string{
		"--network=bridge",
		"FACTORY_NETWORK_ALLOW_DOMAINS=api.github.com,proxy.golang.org",
		"FACTORY_NETWORK_ALLOW_CIDRS=10.0.0.0/24",
	} {
		if !strings.Contains(allowArgs, want) {
			t.Fatalf("allowlist docker args missing %q: %s", want, allowArgs)
		}
	}

	if _, err := runner.PrepareEnv(ctx, PrepareEnvParams{
		EnvID:         "env-host-net",
		WorkspaceDir:  workDir,
		NetworkPolicy: &NetworkPolicy{Mode: "host"},
	}); err == nil {
		t.Fatal("expected error for forbidden host network policy")
	}

	if _, err := runner.PrepareEnv(ctx, PrepareEnvParams{
		EnvID:        "env-bad-token",
		WorkspaceDir: workDir,
		Env: map[string]string{
			"FACTORY_MCP_PROXY_URL":   "http://127.0.0.1:9999/mcp",
			"FACTORY_MCP_PROXY_TOKEN": "too-short",
		},
	}); err == nil {
		t.Fatal("expected error for short non-256-bit MCP proxy token")
	}

	if _, err := runner.PrepareEnv(ctx, PrepareEnvParams{
		EnvID:        "env-pe-hook",
		WorkspaceDir: workDir,
		Config:       map[string]any{"hook_binary_path": peHook},
	}); err == nil {
		t.Fatal("expected error for non-ELF Windows PE hook binary")
	}

	ghDir := filepath.Join(t.TempDir(), ".config", "gh")
	if err := os.MkdirAll(ghDir, 0o700); err != nil {
		t.Fatalf("mkdir fake gh config dir: %v", err)
	}
	if _, err := runner.PrepareEnv(ctx, PrepareEnvParams{
		EnvID:        "env-gh-dir",
		WorkspaceDir: ghDir,
	}); err == nil {
		t.Fatal("expected error when workspace_dir points to ~/.config/gh")
	}

	b64Token := "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	if _, err := runner.PrepareEnv(ctx, PrepareEnvParams{
		EnvID:        "env-nested-proxy",
		WorkspaceDir: workDir,
		Config: map[string]any{
			"session_mcp_proxy": map[string]any{
				"url":   "https://proxy.local:8443/mcp",
				"token": b64Token,
			},
		},
	}); err != nil {
		t.Fatalf("PrepareEnv nested session_mcp_proxy: %v", err)
	}
	nestedArgs := strings.Join(fake.snapshotCalls()[3].Args, " ")
	if !strings.Contains(nestedArgs, "FACTORY_MCP_PROXY_URL=https://proxy.local:8443/mcp") ||
		!strings.Contains(nestedArgs, "FACTORY_MCP_PROXY_TOKEN="+b64Token) {
		t.Fatalf("nested session_mcp_proxy not injected: %s", nestedArgs)
	}
}

func TestDestroyCancelsInFlightExecAndKillsContainerSide(t *testing.T) {
	ctx := context.Background()
	workDir := t.TempDir()
	started := make(chan struct{})
	killedInContainer := make(chan struct{}, 1)

	fake := &fakeDockerExecutor{
		handler: func(runCtx context.Context, spec CommandSpec) (CommandResult, error) {
			if len(spec.Args) == 0 {
				return CommandResult{ExitCode: 0}, nil
			}
			switch spec.Args[0] {
			case "run":
				_, _ = spec.Stdout.Write([]byte("cid-cancel\n"))
				return CommandResult{ExitCode: 0}, nil
			case "exec":
				joined := strings.Join(spec.Args, " ")
				if strings.Contains(joined, "/proc/[0-9]*") {
					select {
					case killedInContainer <- struct{}{}:
					default:
					}
					return CommandResult{ExitCode: 0}, nil
				}
				close(started)
				<-runCtx.Done()
				return CommandResult{ExitCode: -1}, runCtx.Err()
			default:
				return CommandResult{ExitCode: 0}, nil
			}
		},
	}

	runner := NewDockerRunner(fake, nil)
	if _, err := runner.PrepareEnv(ctx, PrepareEnvParams{EnvID: "env-cancel", WorkspaceDir: workDir}); err != nil {
		t.Fatalf("PrepareEnv: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := runner.ExecStage(ctx, ExecStageParams{EnvID: "env-cancel", StageRunID: "sr-cancel", Prompt: "wait"})
		done <- err
	}()

	<-started
	destRes, err := runner.Destroy(ctx, DestroyParams{EnvID: "env-cancel", Force: true})
	if err != nil || !destRes.Destroyed {
		t.Fatalf("Destroy during in-flight exec: %+v err=%v", destRes, err)
	}
	select {
	case execErr := <-done:
		if !errors.Is(execErr, context.Canceled) {
			t.Fatalf("expected context.Canceled from aborted exec, got %v", execErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("in-flight ExecStage did not abort after Destroy")
	}
	select {
	case <-killedInContainer:
	case <-time.After(2 * time.Second):
		t.Fatal("expected container-side kill on Destroy cancellation")
	}
}

func TestExecStageExecShellStreamingStderrCapAndTimeoutKill(t *testing.T) {
	ctx := context.Background()
	workDir := t.TempDir()

	var evMu sync.Mutex
	var events []StreamEventNotification
	fake := &fakeDockerExecutor{
		handler: func(runCtx context.Context, spec CommandSpec) (CommandResult, error) {
			if len(spec.Args) == 0 {
				return CommandResult{ExitCode: 0}, nil
			}
			switch spec.Args[0] {
			case "run":
				_, _ = spec.Stdout.Write([]byte("cid-exec\n"))
				return CommandResult{ExitCode: 0}, nil
			case "exec":
				joined := strings.Join(spec.Args, " ")
				if strings.Contains(joined, "/proc/[0-9]*") {
					return CommandResult{ExitCode: 0}, nil
				}
				if strings.Contains(joined, "hang-cmd") {
					<-runCtx.Done()
					return CommandResult{ExitCode: -1, TimedOut: errors.Is(runCtx.Err(), context.DeadlineExceeded)}, runCtx.Err()
				}
				if strings.Contains(joined, "stderr-spam") {
					_, _ = spec.Stdout.Write([]byte("shell-out"))
					_, _ = spec.Stderr.Write(bytes.Repeat([]byte("E"), 20*1024))
					_, _ = spec.Stderr.Write([]byte("TAIL_8K_END"))
					return CommandResult{ExitCode: 4}, nil
				}
				_, _ = spec.Stdout.Write([]byte("stage-delta-1 "))
				_, _ = spec.Stderr.Write([]byte("stage-warn"))
				_, _ = spec.Stdout.Write([]byte("stage-delta-2"))
				return CommandResult{ExitCode: 0}, nil
			default:
				return CommandResult{ExitCode: 0}, nil
			}
		},
	}

	runner := NewDockerRunner(fake, func(ev StreamEventNotification) {
		evMu.Lock()
		events = append(events, ev)
		evMu.Unlock()
	})

	if _, err := runner.PrepareEnv(ctx, PrepareEnvParams{
		EnvID:        "env-exec",
		WorkspaceDir: workDir,
	}); err != nil {
		t.Fatalf("PrepareEnv: %v", err)
	}

	stageRes, err := runner.ExecStage(ctx, ExecStageParams{
		EnvID:      "env-exec",
		StageRunID: "sr-1",
		Harness:    "codex",
		Model:      "gpt-5",
		Prompt:     "implement feature",
		AfterSeq:   10,
		Env: map[string]string{
			"GH_TOKEN": "must-not-leak",
			"CUSTOM":   "yes",
		},
	})
	if err != nil {
		t.Fatalf("ExecStage: %v", err)
	}
	if stageRes.ExitCode != 0 || stageRes.Output != "stage-delta-1 stage-delta-2" || stageRes.LastSeq != 13 {
		t.Fatalf("unexpected ExecStage result: %+v", stageRes)
	}
	evMu.Lock()
	if len(events) != 3 || events[0].Seq != 11 || events[1].Stream != "stderr" || events[2].Seq != 13 || events[0].StageRunID != "sr-1" {
		evMu.Unlock()
		t.Fatalf("unexpected streamed stage events: %+v", events)
	}
	evMu.Unlock()

	execCalls := fake.snapshotCalls()
	stageArgs := strings.Join(execCalls[1].Args, " ")
	if execCalls[1].Stdin != "implement feature" || strings.Contains(stageArgs, "must-not-leak") || !strings.Contains(stageArgs, "CUSTOM=yes") {
		t.Fatalf("unexpected stage exec call: stdin=%q args=%s", execCalls[1].Stdin, stageArgs)
	}

	shRes, err := runner.ExecShell(ctx, ExecShellParams{
		EnvID:   "env-exec",
		Command: "stderr-spam",
	})
	if err != nil {
		t.Fatalf("ExecShell stderr-spam: %v", err)
	}
	if shRes.ExitCode != 4 || shRes.Stdout != "shell-out" || !shRes.StderrTruncated {
		t.Fatalf("unexpected ExecShell result: %+v", shRes)
	}
	if len(shRes.StderrTail) != DefaultStderrRingBytes || !strings.HasSuffix(shRes.StderrTail, "TAIL_8K_END") {
		t.Fatalf("stderr tail cap violated: len=%d suffix=%q", len(shRes.StderrTail), shRes.StderrTail[max(0, len(shRes.StderrTail)-16):])
	}

	toRes, err := runner.ExecShell(ctx, ExecShellParams{
		EnvID:     "env-exec",
		Command:   "hang-cmd",
		TimeoutMs: 60,
	})
	if err != nil {
		t.Fatalf("ExecShell timeout err: %v", err)
	}
	if !toRes.TimedOut || toRes.ExitCode != -1 {
		t.Fatalf("expected TimedOut=true ExitCode=-1, got %+v", toRes)
	}

	foundKill := false
	for _, c := range fake.snapshotCalls() {
		joined := strings.Join(c.Args, " ")
		if strings.Contains(joined, "/proc/[0-9]*") && strings.Contains(joined, "NEOWARP_EXEC_ID=") && strings.Contains(joined, "cid-exec") {
			foundKill = true
			break
		}
	}
	if !foundKill {
		t.Fatalf("expected container-side kill call after timeout, calls=%+v", fake.snapshotCalls())
	}
}

func TestExportPatchOfflineGitAndMaxBytesCap(t *testing.T) {
	ctx := context.Background()
	workDir := t.TempDir()
	fullPatch := "diff --git a/main.go b/main.go\n+hello\n" + strings.Repeat("x", 200)

	fake := &fakeDockerExecutor{
		handler: func(_ context.Context, spec CommandSpec) (CommandResult, error) {
			if len(spec.Args) == 0 {
				return CommandResult{ExitCode: 0}, nil
			}
			if spec.Args[0] == "run" {
				_, _ = spec.Stdout.Write([]byte("cid-patch\n"))
				return CommandResult{ExitCode: 0}, nil
			}
			joined := strings.Join(spec.Args, " ")
			switch {
			case strings.Contains(joined, "rev-parse --verify main"):
				_, _ = spec.Stdout.Write([]byte("1111111111111111111111111111111111111111\n"))
			case strings.Contains(joined, "rev-parse --verify HEAD"):
				_, _ = spec.Stdout.Write([]byte("2222222222222222222222222222222222222222\n"))
			case strings.Contains(joined, "diff --binary main --"):
				_, _ = spec.Stdout.Write([]byte(fullPatch))
			}
			return CommandResult{ExitCode: 0}, nil
		},
	}

	runner := NewDockerRunner(fake, nil)
	if _, err := runner.PrepareEnv(ctx, PrepareEnvParams{EnvID: "env-patch", WorkspaceDir: workDir}); err != nil {
		t.Fatalf("PrepareEnv: %v", err)
	}

	patchRes, err := runner.ExportPatch(ctx, ExportPatchParams{
		EnvID:    "env-patch",
		BaseRef:  "main",
		MaxBytes: 64,
	})
	if err != nil {
		t.Fatalf("ExportPatch: %v", err)
	}
	if !patchRes.Truncated || len(patchRes.Patch) != 64 || patchRes.Patch != fullPatch[:64] {
		t.Fatalf("unexpected truncated patch: len=%d trunc=%v", len(patchRes.Patch), patchRes.Truncated)
	}
	wantSum := sha256.Sum256([]byte(patchRes.Patch))
	if patchRes.SHA256 != hex.EncodeToString(wantSum[:]) {
		t.Fatalf("patch sha256 mismatch: got %q", patchRes.SHA256)
	}
	if patchRes.BaseSHA != "1111111111111111111111111111111111111111" || patchRes.HeadSHA != "2222222222222222222222222222222222222222" {
		t.Fatalf("unexpected SHAs: base=%q head=%q", patchRes.BaseSHA, patchRes.HeadSHA)
	}

	calls := fake.snapshotCalls()
	diffArgs := strings.Join(calls[len(calls)-1].Args, " ")
	for _, want := range []string{
		"GIT_ALLOW_PROTOCOL=",
		"GIT_NO_LAZY_FETCH=1",
		"GIT_TERMINAL_PROMPT=0",
		"core.hooksPath=/dev/null",
		"safe.directory=/workspace",
	} {
		if !strings.Contains(diffArgs, want) {
			t.Fatalf("export_patch missing offline git hardening %q in: %s", want, diffArgs)
		}
	}

	if _, err := runner.ExportPatch(ctx, ExportPatchParams{EnvID: "env-patch", BaseRef: "--upload-pack=evil"}); err == nil {
		t.Fatal("expected error for option-like git base_ref")
	}
}

func TestDestroyAndShutdownForceRemoveTrackedContainers(t *testing.T) {
	ctx := context.Background()
	workDir := t.TempDir()
	seq := 0
	var mu sync.Mutex
	var removed []string

	fake := &fakeDockerExecutor{
		handler: func(_ context.Context, spec CommandSpec) (CommandResult, error) {
			if len(spec.Args) == 0 {
				return CommandResult{ExitCode: 0}, nil
			}
			switch spec.Args[0] {
			case "run":
				mu.Lock()
				seq++
				id := "cid-" + string(rune('a'-1+seq))
				mu.Unlock()
				_, _ = spec.Stdout.Write([]byte(id + "\n"))
			case "rm":
				if len(spec.Args) >= 3 && spec.Args[1] == "-f" {
					mu.Lock()
					removed = append(removed, spec.Args[2])
					mu.Unlock()
				}
			}
			return CommandResult{ExitCode: 0}, nil
		},
	}

	runner := NewDockerRunner(fake, nil)
	for _, id := range []string{"e1", "e2", "e3"} {
		if _, err := runner.PrepareEnv(ctx, PrepareEnvParams{EnvID: id, WorkspaceDir: workDir}); err != nil {
			t.Fatalf("PrepareEnv %s: %v", id, err)
		}
	}

	d1, err := runner.Destroy(ctx, DestroyParams{EnvID: "e1", Force: true})
	if err != nil || !d1.Destroyed {
		t.Fatalf("Destroy e1: %+v err=%v", d1, err)
	}
	d1Again, err := runner.Destroy(ctx, DestroyParams{EnvID: "e1", Force: true})
	if err != nil || d1Again.Destroyed {
		t.Fatalf("second Destroy e1 should be idempotent false: %+v err=%v", d1Again, err)
	}

	if err := runner.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	mu.Lock()
	gotRemoved := slices.Clone(removed)
	mu.Unlock()
	if !slices.Equal(gotRemoved, []string{"cid-a", "cid-b", "cid-c"}) {
		t.Fatalf("expected docker rm -f for all containers, got %v", gotRemoved)
	}
}

func TestStdioJSONLFullLifecycleE2E(t *testing.T) {
	workDir := t.TempDir()
	fake := &fakeDockerExecutor{
		handler: func(_ context.Context, spec CommandSpec) (CommandResult, error) {
			if len(spec.Args) == 0 {
				return CommandResult{ExitCode: 0}, nil
			}
			switch spec.Args[0] {
			case "version":
				_, _ = spec.Stdout.Write([]byte("27.2.0\n"))
			case "run":
				_, _ = spec.Stdout.Write([]byte("cid-e2e\n"))
			case "exec":
				joined := strings.Join(spec.Args, " ")
				switch {
				case strings.Contains(joined, "rev-parse"):
					_, _ = spec.Stdout.Write([]byte("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"))
				case strings.Contains(joined, "diff --binary"):
					_, _ = spec.Stdout.Write([]byte("diff --git a/f b/f\n+ok\n"))
				case strings.Contains(joined, "echo hi"):
					_, _ = spec.Stdout.Write([]byte("hi\n"))
				default:
					_, _ = spec.Stdout.Write([]byte("stage-ok"))
				}
			}
			return CommandResult{ExitCode: 0}, nil
		},
	}

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	exitCh := make(chan int, 1)
	go func() {
		exitCh <- serveStreams(inR, outW, fake)
		_ = outW.Close()
	}()

	reader := bufio.NewReader(outR)
	var notifications []StreamEventNotification

	callRPC := func(id int, method string, params any) (json.RawMessage, *RPCError) {
		frame := map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}
		raw, _ := json.Marshal(frame)
		raw = append(raw, '\n')
		if _, err := inW.Write(raw); err != nil {
			t.Fatalf("write request %s: %v", method, err)
		}
		for {
			line, err := reader.ReadBytes('\n')
			if err != nil {
				t.Fatalf("read response for %s: %v", method, err)
			}
			var env struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
				Result json.RawMessage `json:"result"`
				Error  *RPCError       `json:"error"`
			}
			if err := json.Unmarshal(line, &env); err != nil {
				t.Fatalf("decode frame %q: %v", string(line), err)
			}
			if env.Method == NotificationRunnerStreamEvent {
				var ev StreamEventNotification
				if err := json.Unmarshal(env.Params, &ev); err != nil {
					t.Fatalf("decode stream_event: %v", err)
				}
				notifications = append(notifications, ev)
				continue
			}
			return env.Result, env.Error
		}
	}

	initRaw, initErr := callRPC(1, MethodRunnerInitialize, InitializeParams{ProtocolVersion: 1, Client: "test"})
	if initErr != nil {
		t.Fatalf("initialize err: %v", initErr)
	}
	var initRes InitializeResult
	_ = json.Unmarshal(initRaw, &initRes)
	if !initRes.Compatible || initRes.UpstreamVersion != "27.2.0" {
		t.Fatalf("unexpected initialize result: %+v", initRes)
	}

	prepRaw, prepErr := callRPC(2, MethodRunnerPrepareEnv, PrepareEnvParams{EnvID: "e2e-1", WorkspaceDir: workDir})
	if prepErr != nil {
		t.Fatalf("prepare_env err: %v", prepErr)
	}
	var prepRes PrepareEnvResult
	_ = json.Unmarshal(prepRaw, &prepRes)
	if prepRes.EnvID != "e2e-1" || prepRes.SandboxTier != 3 {
		t.Fatalf("unexpected prepare_env result: %+v", prepRes)
	}

	stageRaw, stageErr := callRPC(3, MethodRunnerExecStage, ExecStageParams{EnvID: "e2e-1", StageRunID: "sr-e2e", Prompt: "go"})
	if stageErr != nil {
		t.Fatalf("exec_stage err: %v", stageErr)
	}
	var stageRes ExecStageResult
	_ = json.Unmarshal(stageRaw, &stageRes)
	if stageRes.ExitCode != 0 || stageRes.Output != "stage-ok" || stageRes.LastSeq == 0 {
		t.Fatalf("unexpected exec_stage result: %+v", stageRes)
	}

	shRaw, shErr := callRPC(4, MethodRunnerExecShell, ExecShellParams{EnvID: "e2e-1", Command: "echo hi"})
	if shErr != nil {
		t.Fatalf("exec_shell err: %v", shErr)
	}
	var shRes ExecShellResult
	_ = json.Unmarshal(shRaw, &shRes)
	if shRes.ExitCode != 0 || shRes.Stdout != "hi\n" {
		t.Fatalf("unexpected exec_shell result: %+v", shRes)
	}

	_, pauseErr := callRPC(5, MethodRunnerPause, PauseParams{EnvID: "e2e-1"})
	if pauseErr == nil || pauseErr.Code != ErrCodeUnsupported {
		t.Fatalf("expected unsupported pause error, got %v", pauseErr)
	}
	_, resumeErr := callRPC(6, MethodRunnerResume, ResumeParams{EnvID: "e2e-1"})
	if resumeErr == nil || resumeErr.Code != ErrCodeUnsupported {
		t.Fatalf("expected unsupported resume error, got %v", resumeErr)
	}

	patchRaw, patchErr := callRPC(7, MethodRunnerExportPatch, ExportPatchParams{EnvID: "e2e-1"})
	if patchErr != nil {
		t.Fatalf("export_patch err: %v", patchErr)
	}
	var patchRes ExportPatchResult
	_ = json.Unmarshal(patchRaw, &patchRes)
	if !strings.Contains(patchRes.Patch, "+ok") || len(patchRes.SHA256) != 64 {
		t.Fatalf("unexpected export_patch result: %+v", patchRes)
	}

	destRaw, destErr := callRPC(8, MethodRunnerDestroy, DestroyParams{EnvID: "e2e-1", Force: true})
	if destErr != nil {
		t.Fatalf("destroy err: %v", destErr)
	}
	var destRes DestroyResult
	_ = json.Unmarshal(destRaw, &destRes)
	if !destRes.Destroyed {
		t.Fatalf("expected destroyed=true")
	}

	shutRaw, shutErr := callRPC(9, MethodRunnerShutdown, ShutdownParams{Reason: "test"})
	if shutErr != nil {
		t.Fatalf("shutdown err: %v", shutErr)
	}
	var shutRes ShutdownResult
	_ = json.Unmarshal(shutRaw, &shutRes)
	if !shutRes.OK {
		t.Fatalf("expected shutdown ok=true")
	}

	_ = inW.Close()
	select {
	case code := <-exitCh:
		if code != 0 {
			t.Fatalf("serveStreams exited with code %d, want 0", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for serveStreams exit")
	}
	if len(notifications) < 2 {
		t.Fatalf("expected stream_event notifications, got %d", len(notifications))
	}
}

func TestCLIDockerExecutorRealSubprocessAndTimeout(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	exec := CLIDockerExecutor{}

	var outBuf bytes.Buffer
	errBuf := NewRingBuffer(DefaultStderrRingBytes)
	res, err := exec.Run(context.Background(), CommandSpec{
		Binary: exe,
		Args:   []string{"-test.run=^TestHelperCLIProcess$"},
		Env:    append(os.Environ(), "GO_WANT_DOCKER_TEST_HELPER=ok"),
		Stdout: &outBuf,
		Stderr: errBuf,
	})
	if err != nil || res.ExitCode != 0 || outBuf.String() != "helper-stdout" || errBuf.String() != "helper-stderr" {
		t.Fatalf("helper ok mismatch: res=%+v err=%v out=%q errOut=%q", res, err, outBuf.String(), errBuf.String())
	}

	errBuf2 := NewRingBuffer(DefaultStderrRingBytes)
	res7, err := exec.Run(context.Background(), CommandSpec{
		Binary: exe,
		Args:   []string{"-test.run=^TestHelperCLIProcess$"},
		Env:    append(os.Environ(), "GO_WANT_DOCKER_TEST_HELPER=exit7"),
		Stderr: errBuf2,
	})
	if err != nil || res7.ExitCode != 7 || errBuf2.String() != "boom" {
		t.Fatalf("helper exit7 mismatch: res=%+v err=%v errOut=%q", res7, err, errBuf2.String())
	}

	timeoutCtx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	resTO, toErr := exec.Run(timeoutCtx, CommandSpec{
		Binary: exe,
		Args:   []string{"-test.run=^TestHelperCLIProcess$"},
		Env:    append(os.Environ(), "GO_WANT_DOCKER_TEST_HELPER=sleep"),
	})
	if !resTO.TimedOut || !errors.Is(toErr, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Fatalf("helper timeout mismatch: res=%+v err=%v elapsed=%s", resTO, toErr, time.Since(start))
	}
}
