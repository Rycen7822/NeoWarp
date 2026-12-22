package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/runtime/terminal"
)

func TestBudgetManagerDefaultsAndGlobal256MiBCap(t *testing.T) {
	bm := NewDefaultBudgetManager()
	cfg := bm.Config()
	if cfg.PerTerminalScrollbackBytes != 4<<20 {
		t.Fatalf("PerTerminalScrollbackBytes = %d, want 4 MiB", cfg.PerTerminalScrollbackBytes)
	}
	if cfg.GlobalScrollbackBytes != 256<<20 {
		t.Fatalf("GlobalScrollbackBytes = %d, want 256 MiB", cfg.GlobalScrollbackBytes)
	}
	if cfg.ImageLimitBytes >= 0 {
		t.Fatalf("ImageLimitBytes = %d, want < 0 (disabled by default)", cfg.ImageLimitBytes)
	}
	if cfg.InputQueueBytes != 1<<20 {
		t.Fatalf("InputQueueBytes = %d, want 1 MiB", cfg.InputQueueBytes)
	}
	if cfg.QueryQueueBytes != 64<<10 {
		t.Fatalf("QueryQueueBytes = %d, want 64 KiB", cfg.QueryQueueBytes)
	}

	if _, err := bm.Reserve("", 0); !errors.Is(err, ErrEmptySessionID) {
		t.Fatalf("Reserve empty ID err = %v, want ErrEmptySessionID", err)
	}

	for i := range 64 {
		id := fmt.Sprintf("sess-%d", i)
		req := 0
		if i == 0 {
			req = 10 << 20
		}
		granted, err := bm.Reserve(id, req)
		if err != nil {
			t.Fatalf("Reserve(%s) unexpected error: %v", id, err)
		}
		if granted != 4<<20 {
			t.Fatalf("Reserve(%s) granted = %d, want 4 MiB", id, granted)
		}
	}

	snap := bm.Snapshot()
	if snap.ActiveSessions != 64 || snap.ReservedScrollback != 256<<20 || snap.GlobalScrollbackLimit != 256<<20 {
		t.Fatalf("unexpected saturated snapshot: %+v", snap)
	}
	if bm.Remaining() != 0 {
		t.Fatalf("Remaining = %d, want 0", bm.Remaining())
	}

	if granted, err := bm.Reserve("sess-overflow", 0); !errors.Is(err, terminal.ErrBudgetExceeded) || granted != 0 {
		t.Fatalf("65th Reserve = (%d, %v), want (0, ErrBudgetExceeded)", granted, err)
	}

	bm.Release("sess-3")
	bm.Release("sess-3")
	if bm.Remaining() != 4<<20 {
		t.Fatalf("Remaining after Release = %d, want 4 MiB", bm.Remaining())
	}

	granted, err := bm.ReserveReplica("runner-1", "gui-mirror", 0)
	if err != nil || granted != 4<<20 {
		t.Fatalf("ReserveReplica = (%d, %v), want (4 MiB, nil)", granted, err)
	}
	if _, err := bm.ReserveReplica("runner-1", "gui-mirror-2", 0); !errors.Is(err, terminal.ErrBudgetExceeded) {
		t.Fatalf("second replica beyond 256 MiB err = %v, want ErrBudgetExceeded", err)
	}
	bm.ReleaseReplica("runner-1", "gui-mirror")

	for i := range 64 {
		bm.Release(fmt.Sprintf("sess-%d", i))
	}
	final := bm.Snapshot()
	if final.ActiveSessions != 0 || final.ReservedScrollback != 0 {
		t.Fatalf("residual budget after releasing all sessions: %+v", final)
	}
}

func TestBudgetManagerReserveUpdateAndOverflowPolicies(t *testing.T) {
	t.Run("re_reserve_update_preserves_prior_on_overflow", func(t *testing.T) {
		bm := NewBudgetManager(terminal.BudgetConfig{
			PerTerminalScrollbackBytes: 4 << 20,
			GlobalScrollbackBytes:      6 << 20,
		})
		if _, err := bm.Reserve("a", 3<<20); err != nil {
			t.Fatal(err)
		}
		if _, err := bm.Reserve("b", 2<<20); err != nil {
			t.Fatal(err)
		}
		if _, err := bm.Reserve("b", 4<<20); !errors.Is(err, terminal.ErrBudgetExceeded) {
			t.Fatalf("expected ErrBudgetExceeded, got %v", err)
		}
		if got := bm.ReservedFor("b"); got != 2<<20 {
			t.Fatalf("prior reservation corrupted: got %d, want 2 MiB", got)
		}
		if got, err := bm.Reserve("b", 3<<20); err != nil || got != 3<<20 {
			t.Fatalf("Reserve(b, 3 MiB) = (%d, %v), want (3 MiB, nil)", got, err)
		}
	})

	t.Run("overflow_clamp", func(t *testing.T) {
		bm := NewBudgetManager(terminal.BudgetConfig{
			PerTerminalScrollbackBytes: 4 << 20,
			GlobalScrollbackBytes:      6 << 20,
		}, WithOverflowPolicy(OverflowClamp))

		if got, err := bm.Reserve("a", 4<<20); err != nil || got != 4<<20 {
			t.Fatalf("Reserve(a) = (%d, %v)", got, err)
		}
		if got, err := bm.Reserve("b", 4<<20); err != nil || got != 2<<20 {
			t.Fatalf("Reserve(b) clamped = (%d, %v), want (2 MiB, nil)", got, err)
		}
		if got, err := bm.Reserve("c", 4<<20); !errors.Is(err, terminal.ErrBudgetExceeded) || got != 0 {
			t.Fatalf("Reserve(c) at zero headroom = (%d, %v), want (0, ErrBudgetExceeded)", got, err)
		}
	})

	t.Run("overflow_evict_lru", func(t *testing.T) {
		var evicted []string
		bm := NewBudgetManager(terminal.BudgetConfig{
			PerTerminalScrollbackBytes: 4 << 20,
			GlobalScrollbackBytes:      8 << 20,
		}, WithOverflowPolicy(OverflowEvictLRU), WithEvictionHandler(func(id string, freed int) {
			evicted = append(evicted, fmt.Sprintf("%s:%d", id, freed))
		}))

		if _, err := bm.Reserve("oldest", 4<<20); err != nil {
			t.Fatal(err)
		}
		if _, err := bm.Reserve("newer", 4<<20); err != nil {
			t.Fatal(err)
		}
		if got, err := bm.Reserve("newest", 4<<20); err != nil || got != 4<<20 {
			t.Fatalf("Reserve(newest) = (%d, %v), want (4 MiB, nil)", got, err)
		}
		if len(evicted) != 1 || evicted[0] != fmt.Sprintf("oldest:%d", 4<<20) {
			t.Fatalf("evicted = %v, want [oldest:%d]", evicted, 4<<20)
		}
		if bm.ReservedFor("oldest") != 0 || bm.ReservedFor("newer") != 4<<20 || bm.ReservedFor("newest") != 4<<20 {
			t.Fatalf("unexpected post-evict reservations: oldest=%d newer=%d newest=%d",
				bm.ReservedFor("oldest"), bm.ReservedFor("newer"), bm.ReservedFor("newest"))
		}
	})

	t.Run("zero_config_normalizes_image_limit_negative", func(t *testing.T) {
		bm := NewBudgetManager(terminal.BudgetConfig{})
		cfg := bm.Config()
		if cfg.ImageLimitBytes != -1 {
			t.Fatalf("ImageLimitBytes = %d, want -1", cfg.ImageLimitBytes)
		}
		eff := bm.EffectiveSpecBudget(terminal.SessionLaunchSpec{
			Budget: terminal.BudgetConfig{
				PerTerminalScrollbackBytes: 12 << 20,
				InputQueueBytes:            8 << 20,
			},
		})
		if eff.PerTerminalScrollbackBytes != 4<<20 || eff.InputQueueBytes != 1<<20 || eff.ImageLimitBytes != -1 {
			t.Fatalf("unexpected EffectiveSpecBudget: %+v", eff)
		}
	})

	t.Run("max_per_terminal_and_protected_lru_touch", func(t *testing.T) {
		var evicted []string
		bm := NewBudgetManager(terminal.BudgetConfig{
			PerTerminalScrollbackBytes: 4 << 20,
			GlobalScrollbackBytes:      32 << 20,
		},
			WithMaxPerTerminalScrollback(16<<20),
			WithOverflowPolicy(OverflowEvictLRU),
			WithEvictionProtection(func(id string) bool { return id == "active" }),
			WithEvictionHandler(func(id string, _ int) { evicted = append(evicted, id) }),
		)
		eff := bm.EffectiveSpecBudget(terminal.SessionLaunchSpec{
			Budget: terminal.BudgetConfig{PerTerminalScrollbackBytes: 16 << 20},
		})
		if eff.PerTerminalScrollbackBytes != 16<<20 {
			t.Fatalf("EffectiveSpecBudget(16 MiB) = %d, want 16 MiB", eff.PerTerminalScrollbackBytes)
		}
		if _, err := bm.Reserve("active", 16<<20); err != nil {
			t.Fatal(err)
		}
		if _, err := bm.Reserve("bg-old", 8<<20); err != nil {
			t.Fatal(err)
		}
		if _, err := bm.Reserve("bg-mid", 8<<20); err != nil {
			t.Fatal(err)
		}
		bm.Touch("bg-old")
		if got, err := bm.Reserve("new", 8<<20); err != nil || got != 8<<20 {
			t.Fatalf("Reserve(new) = (%d, %v), want (8 MiB, nil)", got, err)
		}
		if len(evicted) != 1 || evicted[0] != "bg-mid" {
			t.Fatalf("evicted = %v, want [bg-mid] (active protected, bg-old touched)", evicted)
		}
	})

	t.Run("isProtected callback does not hold BudgetManager mutex", func(t *testing.T) {
		var bm *BudgetManager
		called := false
		bm = NewBudgetManager(
			terminal.BudgetConfig{
				PerTerminalScrollbackBytes: 8 << 20,
				GlobalScrollbackBytes:      8 << 20,
			},
			WithOverflowPolicy(OverflowEvictLRU),
			WithEvictionProtection(func(_ string) bool {
				called = true
				_ = bm.Config()
				return false
			}),
		)
		if _, err := bm.Reserve("s1", 8<<20); err != nil {
			t.Fatal(err)
		}
		if _, err := bm.Reserve("s2", 8<<20); err != nil {
			t.Fatalf("Reserve(s2): %v", err)
		}
		if !called {
			t.Fatal("expected isProtected callback to run")
		}
	})
}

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

func TestSplitTreeSplitClosePromoteAndRatioClamp(t *testing.T) {
	tree := NewSplitTree("p1", "s1")
	if tree.LeafCount() != 1 || tree.ActivePaneID() != "p1" {
		t.Fatalf("initial tree leafCount=%d active=%q", tree.LeafCount(), tree.ActivePaneID())
	}

	if err := tree.Split("p1", terminal.SplitHorizontal, "n1", "p2", "s2", 0.01); err != nil {
		t.Fatalf("Split horizontal: %v", err)
	}
	if tree.ActivePaneID() != "p2" || tree.LeafCount() != 2 {
		t.Fatalf("after H split active=%q leaves=%d", tree.ActivePaneID(), tree.LeafCount())
	}
	n1, ok := tree.FindSplit("n1")
	if !ok || n1.Ratio != MinSplitRatio {
		t.Fatalf("n1 ratio = %v, want %v", n1, MinSplitRatio)
	}

	if err := tree.Resize("n1", 0.99); err != nil {
		t.Fatal(err)
	}
	if n, _ := tree.FindSplit("n1"); n.Ratio != MaxSplitRatio {
		t.Fatalf("clamped high ratio = %v, want %v", n.Ratio, MaxSplitRatio)
	}
	if err := tree.Resize("n1", -2.0); err != nil {
		t.Fatal(err)
	}
	if n, _ := tree.FindSplit("n1"); n.Ratio != MinSplitRatio {
		t.Fatalf("clamped low ratio = %v, want %v", n.Ratio, MinSplitRatio)
	}
	if err := tree.Resize("n1", float32(math.NaN())); err != nil {
		t.Fatal(err)
	}
	if n, _ := tree.FindSplit("n1"); n.Ratio != DefaultSplitRatio {
		t.Fatalf("NaN ratio = %v, want %v", n.Ratio, DefaultSplitRatio)
	}
	if err := tree.Resize("n1", 0.6); err != nil {
		t.Fatal(err)
	}
	if n, _ := tree.FindSplit("n1"); n.Ratio != 0.6 {
		t.Fatalf("valid ratio = %v, want 0.6", n.Ratio)
	}

	if err := tree.Split("p2", terminal.SplitVertical, "n2", "p3", "s3", 0.5); err != nil {
		t.Fatalf("Split vertical: %v", err)
	}
	if tree.LeafCount() != 3 || tree.ActivePaneID() != "p3" {
		t.Fatalf("after V split active=%q leaves=%d", tree.ActivePaneID(), tree.LeafCount())
	}

	sid, promoted, empty, err := tree.Close("p3")
	if err != nil || sid != "s3" || !promoted || empty {
		t.Fatalf("Close(p3) = (%q, %v, %v, %v)", sid, promoted, empty, err)
	}
	if tree.ActivePaneID() != "p2" || tree.LeafCount() != 2 {
		t.Fatalf("after closing p3 active=%q leaves=%d", tree.ActivePaneID(), tree.LeafCount())
	}
	if _, exists := tree.FindSplit("n2"); exists {
		t.Fatal("split node n2 should have been removed after sibling promotion")
	}

	sid, promoted, empty, err = tree.Close("p1")
	if err != nil || sid != "s1" || !promoted || empty {
		t.Fatalf("Close(p1) = (%q, %v, %v, %v)", sid, promoted, empty, err)
	}
	root := tree.Root()
	if root == nil || !root.IsLeaf() || root.ID != "p2" || tree.ActivePaneID() != "p2" {
		t.Fatalf("expected p2 promoted to root, got root=%+v active=%q", root, tree.ActivePaneID())
	}

	sid, promoted, empty, err = tree.Close("p2")
	if err != nil || sid != "s2" || promoted || !empty || !tree.IsEmpty() {
		t.Fatalf("Close(p2) = (%q, %v, %v, %v) isEmpty=%v", sid, promoted, empty, err, tree.IsEmpty())
	}

	if err := tree.Split("p1", terminal.SplitHorizontal, "n", "p", "s", 0.5); !errors.Is(err, ErrEmptySplitTree) {
		t.Fatalf("Split on empty tree err = %v, want ErrEmptySplitTree", err)
	}
}

func TestSplitTreeFocusNavigation(t *testing.T) {
	tree := NewSplitTree("p1", "s1")
	if err := tree.Split("p1", terminal.SplitHorizontal, "n1", "p2", "s2", 0.5); err != nil {
		t.Fatal(err)
	}
	if err := tree.Split("p2", terminal.SplitVertical, "n2", "p3", "s3", 0.5); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"p1", "p2", "p3"} {
		got, err := tree.FocusDir(FocusNext)
		if err != nil || got != want {
			t.Fatalf("FocusNext = (%q, %v), want %q", got, err, want)
		}
	}
	for _, want := range []string{"p2", "p1", "p3"} {
		got, err := tree.FocusDir(FocusPrev)
		if err != nil || got != want {
			t.Fatalf("FocusPrev = (%q, %v), want %q", got, err, want)
		}
	}

	if got, err := tree.FocusDir(FocusUp); err != nil || got != "p2" {
		t.Fatalf("p3 FocusUp = (%q, %v), want p2", got, err)
	}
	if got, err := tree.FocusDir(FocusDown); err != nil || got != "p3" {
		t.Fatalf("p2 FocusDown = (%q, %v), want p3", got, err)
	}
	if got, err := tree.FocusDir(FocusLeft); err != nil || got != "p1" {
		t.Fatalf("p3 FocusLeft = (%q, %v), want p1", got, err)
	}
	if got, err := tree.FocusDir(FocusLeft); err != nil || got != "p1" {
		t.Fatalf("p1 FocusLeft at edge = (%q, %v), want p1", got, err)
	}
	if got, err := tree.FocusDir(FocusRight); err != nil || (got != "p2" && got != "p3") {
		t.Fatalf("p1 FocusRight = (%q, %v), want p2 or p3", got, err)
	}
}

func TestSplitTreeSerializationAndTabLayout(t *testing.T) {
	tree := NewSplitTree("p1", "s1")
	if err := tree.Split("p1", terminal.SplitHorizontal, "n1", "p2", "s2", 0.35); err != nil {
		t.Fatal(err)
	}

	meta := map[string]TabMetadata{
		"p1": {Title: "Local", Host: terminal.HostLocal, Shell: terminal.ShellPwsh, CWD: `D:\dev\proj`},
		"p2": {Title: "Ubuntu", Host: terminal.HostWSL, WSLDistro: "Ubuntu-24.04", Shell: terminal.ShellZsh, CWD: "/home/dev"},
	}

	layout := tree.ToTabLayout(func(paneID string) TabMetadata { return meta[paneID] })
	wantLayout := config.TabLayout{
		Title:     "Ubuntu",
		Host:      "wsl",
		WSLDistro: "Ubuntu-24.04",
		Shell:     "zsh",
		CWD:       "/home/dev",
	}
	if layout != wantLayout {
		t.Fatalf("ToTabLayout = %+v, want %+v", layout, wantLayout)
	}

	rebuilt, spec := FromTabLayout(layout, "restored-pane", "restored-sess")
	if rebuilt.ActivePaneID() != "restored-pane" || rebuilt.LeafCount() != 1 {
		t.Fatalf("FromTabLayout tree unexpected: active=%q leaves=%d", rebuilt.ActivePaneID(), rebuilt.LeafCount())
	}
	if spec.Host != terminal.HostWSL || spec.WSLDistro != "Ubuntu-24.04" ||
		spec.Shell != terminal.ShellZsh || spec.CWD != "/home/dev" {
		t.Fatalf("FromTabLayout spec unexpected: %+v", spec)
	}

	raw, err := json.Marshal(tree)
	if err != nil {
		t.Fatalf("MarshalJSON: %v", err)
	}
	var decoded SplitTree
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("UnmarshalJSON: %v", err)
	}
	if decoded.ActivePaneID() != "p2" || decoded.LeafCount() != 2 {
		t.Fatalf("decoded tree active=%q leaves=%d", decoded.ActivePaneID(), decoded.LeafCount())
	}
	if n, ok := decoded.FindSplit("n1"); !ok || n.Ratio != 0.35 || n.Direction != terminal.SplitHorizontal {
		t.Fatalf("decoded split node mismatch: %+v", n)
	}
}
