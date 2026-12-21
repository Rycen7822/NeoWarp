package session

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Rycen7822/NeoWarp/internal/terminal"
)

func envSliceToMap(env []string) map[string]string {
	m := make(map[string]string, len(env))
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			m[k] = v
		}
	}
	return m
}

func TestSealTerminalEnvDenylistAndD7Gate(t *testing.T) {
	base := []string{
		"PATH=/usr/bin",
		"FOO=bar",
		"NEOWARP_INPUT_MODE=warp",
		"OAUTH_REFRESH_TOKEN=secret-refresh",
		"google_oauth_refresh_token=secret-google",
		"NEOWARP_AUTH_TOKEN=secret-auth",
		"neowarp_bot_tools_token=secret-bot-tools",
		"NEOWARP_MCP_TOKEN=secret-mcp",
		"NEOWARP_MCP_URL=http://127.0.0.1:9999/ade/mcp",
		"NEOWARP_INTERNAL_DEBUG=1",
		"MYGO_GPU=0",
		"CUSTOM_SECRET=topsecret",
		"NEOWARP_IPC_ENDPOINT=stale-pipe",
		"NEOWARP_WORKSPACE_ID=stale-ws",
		"NEOWARP_TAB_ID=stale-tab",
		"NEOWARP_PANE_ID=stale-pane",
		"NEOWARP_TERMINAL_LIFECYCLE_ID=stale-sess",
		"NEOWARP_CLI_PATH=stale-cli",
		"WSLENV=USER_KEEP/u:NEOWARP_AUTH_TOKEN/u:NEOWARP_IPC_ENDPOINT/u:CUSTOM_SECRET/u",
	}
	origCopy := slices.Clone(base)

	t.Run("D7 off scrubs secrets and self-control context", func(t *testing.T) {
		sealed := SealTerminalEnv(base, SealEnvOptions{
			SelfControlEnabled: false,
			IPCEndpoint:        `\\.\pipe\neowarp-test`,
			WorkspaceID:        "ws-1",
			TabID:              "tab-1",
			PaneID:             "pane-1",
			LifecycleID:        "sess-1",
			CLIPath:            filepath.Join(".", "neowarpd"),
			ExtraDenylist:      []string{"custom_secret"},
		})
		if !slices.Equal(base, origCopy) {
			t.Fatal("SealTerminalEnv mutated caller base slice")
		}
		got := envSliceToMap(sealed)
		for _, kept := range []string{"PATH", "FOO", "NEOWARP_INPUT_MODE"} {
			if got[kept] == "" {
				t.Fatalf("expected non-sensitive var %s to be preserved, got %+v", kept, got)
			}
		}
		for _, stripped := range []string{
			"OAUTH_REFRESH_TOKEN",
			"google_oauth_refresh_token",
			"NEOWARP_AUTH_TOKEN",
			"neowarp_bot_tools_token",
			"NEOWARP_MCP_TOKEN",
			"NEOWARP_MCP_URL",
			"NEOWARP_INTERNAL_DEBUG",
			"MYGO_GPU",
			"CUSTOM_SECRET",
			EnvIPCEndpoint,
			EnvWorkspaceID,
			EnvTabID,
			EnvPaneID,
			EnvTerminalLifecycleID,
			EnvCLIPath,
		} {
			if _, exists := got[stripped]; exists {
				t.Fatalf("expected %s to be stripped when D7 is off", stripped)
			}
		}
		if got["WSLENV"] != "USER_KEEP/u" {
			t.Fatalf("WSLENV = %q, want %q", got["WSLENV"], "USER_KEEP/u")
		}
	})

	t.Run("D7 on injects context with abs CLI path and still scrubs secrets", func(t *testing.T) {
		relCLI := filepath.Join(".", "bin", "neowarpd")
		wantAbsCLI, err := filepath.Abs(relCLI)
		if err != nil {
			t.Fatalf("filepath.Abs: %v", err)
		}

		sealed := SealTerminalEnv(base, SealEnvOptions{
			SelfControlEnabled: true,
			IPCEndpoint:        `\\.\pipe\neowarp-live`,
			WorkspaceID:        "ws-42",
			TabID:              "tab-7",
			PaneID:             "pane-9",
			LifecycleID:        "sess-11",
			CLIPath:            relCLI,
			ExtraDenylist:      []string{"CUSTOM_SECRET"},
		})
		got := envSliceToMap(sealed)
		if got[EnvIPCEndpoint] != `\\.\pipe\neowarp-live` {
			t.Fatalf("%s = %q", EnvIPCEndpoint, got[EnvIPCEndpoint])
		}
		if got[EnvWorkspaceID] != "ws-42" || got[EnvTabID] != "tab-7" ||
			got[EnvPaneID] != "pane-9" || got[EnvTerminalLifecycleID] != "sess-11" {
			t.Fatalf("unexpected injected context: %+v", got)
		}
		if got[EnvCLIPath] != wantAbsCLI || !filepath.IsAbs(got[EnvCLIPath]) {
			t.Fatalf("%s = %q, want abs %q", EnvCLIPath, got[EnvCLIPath], wantAbsCLI)
		}
		for _, stripped := range []string{
			"OAUTH_REFRESH_TOKEN",
			"NEOWARP_AUTH_TOKEN",
			"NEOWARP_BOT_TOOLS_TOKEN",
			"NEOWARP_MCP_TOKEN",
			"CUSTOM_SECRET",
		} {
			if _, exists := got[stripped]; exists {
				t.Fatalf("denylisted %s leaked when D7 is on", stripped)
			}
		}
	})
}

func TestSealTerminalEnvWSLPropagation(t *testing.T) {
	relCLI := filepath.Join(".", "neowarpd.exe")
	wantAbsCLI, err := filepath.Abs(relCLI)
	if err != nil {
		t.Fatalf("filepath.Abs: %v", err)
	}

	base := []string{
		"USER_KEEP=1",
		"OAUTH_REFRESH_TOKEN=secret",
		"NEOWARP_CLI_PATH=stale",
		"WSLENV=USER_KEEP/u:OAUTH_REFRESH_TOKEN/u:NEOWARP_CLI_PATH/u",
	}

	sealed := SealTerminalEnv(base, SealEnvOptions{
		SelfControlEnabled: true,
		IPCEndpoint:        `\\.\pipe\neowarp-wsl`,
		WorkspaceID:        "ws-wsl",
		TabID:              "tab-2",
		PaneID:             "pane-3",
		LifecycleID:        "sess-4",
		CLIPath:            relCLI,
		WSLDistro:          "Ubuntu-24.04",
	})
	got := envSliceToMap(sealed)
	if _, exists := got["OAUTH_REFRESH_TOKEN"]; exists {
		t.Fatal("OAUTH_REFRESH_TOKEN was not scrubbed in WSL env")
	}
	if got[EnvCLIPath] != wantAbsCLI {
		t.Fatalf("%s = %q, want %q", EnvCLIPath, got[EnvCLIPath], wantAbsCLI)
	}

	wslenv := got["WSLENV"]
	if strings.Contains(wslenv, "//") || strings.Contains(wslenv, "/p/u") || strings.Contains(wslenv, "/u/p") {
		t.Fatalf("WSLENV must use single-slash combined flags, got %q", wslenv)
	}
	if strings.Contains(wslenv, "OAUTH_REFRESH_TOKEN") {
		t.Fatalf("WSLENV leaked scrubbed secret: %q", wslenv)
	}
	parts := strings.Split(wslenv, ":")
	for _, want := range []string{
		"USER_KEEP/u",
		EnvIPCEndpoint + "/u",
		EnvWorkspaceID + "/u",
		EnvTabID + "/u",
		EnvPaneID + "/u",
		EnvTerminalLifecycleID + "/u",
		EnvCLIPath + "/pu",
	} {
		if !slices.Contains(parts, want) {
			t.Fatalf("WSLENV %q missing %q", wslenv, want)
		}
	}

	partial := SealTerminalEnv(nil, SealEnvOptions{
		SelfControlEnabled: true,
		TabID:              "tab-only",
		WSLDistro:          "Ubuntu-24.04",
	})
	partialMap := envSliceToMap(partial)
	if partialMap["WSLENV"] != EnvTabID+"/u" {
		t.Fatalf("partial WSLENV = %q, want %q", partialMap["WSLENV"], EnvTabID+"/u")
	}
}

func TestTabManagerSealsSessionEnvOnLaunch(t *testing.T) {
	ctx := context.Background()
	var enabled atomic.Bool
	enabled.Store(true)

	relCLI := filepath.Join(".", "neowarpd")
	wantAbsCLI, err := filepath.Abs(relCLI)
	if err != nil {
		t.Fatalf("filepath.Abs: %v", err)
	}

	ff := newFakeFactory()
	mgr := NewTabManager(ff.make, WithEnvSealProvider(func(
		tabID, paneID string,
		spec terminal.SessionLaunchSpec,
	) SealEnvOptions {
		if !enabled.Load() {
			return SealEnvOptions{WSLDistro: spec.WSLDistro}
		}
		return SealEnvOptions{
			SelfControlEnabled: true,
			IPCEndpoint:        `\\.\pipe\neowarp-mgr`,
			WorkspaceID:        "ws-mgr",
			CLIPath:            relCLI,
		}
	}))
	defer func() { _ = mgr.CloseAll() }()

	tab, err := mgr.OpenTab(ctx, terminal.SessionLaunchSpec{
		Host:      terminal.HostWSL,
		WSLDistro: "Ubuntu-24.04",
		Env: []string{
			"FOO=bar",
			"NEOWARP_AUTH_TOKEN=must-strip",
			"OAUTH_REFRESH_TOKEN=must-strip",
		},
	})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	h1 := ff.get(tab.Root.SessionID)
	if h1 == nil {
		t.Fatal("missing created handle for tab")
	}
	m1 := envSliceToMap(h1.spec.Env)
	if m1["FOO"] != "bar" {
		t.Fatalf("FOO missing from sealed launch spec: %+v", m1)
	}
	if _, leaked := m1["NEOWARP_AUTH_TOKEN"]; leaked {
		t.Fatal("NEOWARP_AUTH_TOKEN leaked into TabManager launch spec")
	}
	if m1[EnvTabID] != tab.ID || m1[EnvPaneID] != tab.ActivePaneID ||
		m1[EnvTerminalLifecycleID] != tab.Root.SessionID || m1[EnvCLIPath] != wantAbsCLI {
		t.Fatalf("unexpected TabManager injected context: %+v", m1)
	}
	if !strings.Contains(m1["WSLENV"], EnvCLIPath+"/pu") || !strings.Contains(m1["WSLENV"], EnvTabID+"/u") {
		t.Fatalf("expected WSLENV propagation on WSL tab, got %q", m1["WSLENV"])
	}

	splitTab, err := mgr.SplitPane(ctx, tab.ActivePaneID, terminal.SplitHorizontal, terminal.SessionLaunchSpec{})
	if err != nil {
		t.Fatalf("SplitPane: %v", err)
	}
	p2 := splitTab.ActivePaneID
	h2Raw, ok := mgr.SessionHandle(p2)
	if !ok {
		t.Fatal("missing split pane handle")
	}
	h2 := h2Raw.(*fakeHandle)
	m2 := envSliceToMap(h2.spec.Env)
	if m2[EnvTabID] != tab.ID || m2[EnvPaneID] != p2 || m2[EnvTerminalLifecycleID] != h2.id {
		t.Fatalf("split pane sealed env mismatch: %+v", m2)
	}

	enabled.Store(false)
	if err := mgr.CloseTab(tab.ID); err != nil {
		t.Fatalf("CloseTab: %v", err)
	}
	reopened, err := mgr.UndoCloseTab(ctx)
	if err != nil {
		t.Fatalf("UndoCloseTab: %v", err)
	}
	h3 := ff.get(reopened.Root.SessionID)
	m3 := envSliceToMap(h3.spec.Env)
	for _, key := range []string{
		EnvIPCEndpoint, EnvWorkspaceID, EnvTabID, EnvPaneID, EnvTerminalLifecycleID, EnvCLIPath,
	} {
		if _, exists := m3[key]; exists {
			t.Fatalf("expected %s to be stripped on reopen after D7 disabled, got %+v", key, m3)
		}
	}
	if strings.Contains(m3["WSLENV"], "NEOWARP_") {
		t.Fatalf("expected stale NEOWARP_* removed from WSLENV after D7 disabled, got %q", m3["WSLENV"])
	}
}
