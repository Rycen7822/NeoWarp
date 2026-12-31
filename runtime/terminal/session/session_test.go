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
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

type fakeHandle struct {
	id   string
	spec terminal.SessionLaunchSpec

	mu           sync.Mutex
	visible      bool
	focused      bool
	closed       bool
	visibleCalls []bool
	focusedCalls []bool
	closeCalls   int
}

func (f *fakeHandle) ID() string                       { return f.id }
func (f *fakeHandle) Spec() terminal.SessionLaunchSpec { return f.spec }
func (f *fakeHandle) Resize(_, _ int) error            { return nil }

func (f *fakeHandle) SetVisible(v bool) {
	f.mu.Lock()
	f.visible = v
	f.visibleCalls = append(f.visibleCalls, v)
	f.mu.Unlock()
}

func (f *fakeHandle) SetFocused(v bool) {
	f.mu.Lock()
	f.focused = v
	f.focusedCalls = append(f.focusedCalls, v)
	f.mu.Unlock()
}

func (f *fakeHandle) Close() error {
	f.mu.Lock()
	f.closed = true
	f.closeCalls++
	f.mu.Unlock()
	return nil
}

func (f *fakeHandle) state() (visible, focused, closed bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.visible, f.focused, f.closed
}

type fakeFactory struct {
	created atomic.Int64
	mu      sync.Mutex
	handles map[string]*fakeHandle
	failErr error
}

func newFakeFactory() *fakeFactory {
	return &fakeFactory{handles: make(map[string]*fakeHandle)}
}

func (ff *fakeFactory) make(_ context.Context, spec terminal.SessionLaunchSpec) (terminal.SessionHandle, error) {
	ff.mu.Lock()
	err := ff.failErr
	ff.mu.Unlock()
	if err != nil {
		return nil, err
	}
	h := &fakeHandle{id: spec.SessionID, spec: spec}
	ff.created.Add(1)
	ff.mu.Lock()
	ff.handles[spec.SessionID] = h
	ff.mu.Unlock()
	return h, nil
}

func (ff *fakeFactory) get(sessionID string) *fakeHandle {
	ff.mu.Lock()
	defer ff.mu.Unlock()
	return ff.handles[sessionID]
}

func TestTabManagerDormantZeroEagerCreationUntilActivation(t *testing.T) {
	ff := newFakeFactory()
	bm := NewBudgetManager(terminal.BudgetConfig{
		PerTerminalScrollbackBytes: 4 << 20,
		GlobalScrollbackBytes:      64 << 20,
	})
	mgr := NewTabManager(ff.make, WithBudget(bm))
	defer func() { _ = mgr.CloseAll() }()

	layouts := []config.TabLayout{
		{Title: "Main", Host: "local", Shell: "pwsh", CWD: `D:\dev\main`},
		{Title: "Ubuntu", Host: "wsl", WSLDistro: "Ubuntu-24.04", Shell: "zsh", CWD: "/home/dev"},
		{Title: "Logs", Host: "local", Shell: "bash", CWD: `D:\dev\logs`},
	}

	restored, err := mgr.RestoreTabs(layouts)
	if err != nil {
		t.Fatalf("RestoreTabs: %v", err)
	}
	if len(restored) != 3 {
		t.Fatalf("restored count = %d, want 3", len(restored))
	}
	if ff.created.Load() != 0 {
		t.Fatalf("factory called %d times on RestoreTabs, want 0", ff.created.Load())
	}
	if snap := bm.Snapshot(); snap.ActiveSessions != 0 || snap.ReservedScrollback != 0 {
		t.Fatalf("budget reserved on dormant RestoreTabs: %+v", snap)
	}
	for _, tab := range restored {
		if !mgr.IsTabDormant(tab.ID) || tab.Visible {
			t.Fatalf("expected tab %s dormant and hidden, got dormant=%v visible=%v",
				tab.ID, mgr.IsTabDormant(tab.ID), tab.Visible)
		}
	}

	bgTab, err := mgr.OpenBackgroundTab(terminal.SessionLaunchSpec{
		Host: terminal.HostLocal,
		CWD:  `D:\dev\bg`,
	}, "Background")
	if err != nil {
		t.Fatalf("OpenBackgroundTab: %v", err)
	}
	if ff.created.Load() != 0 || !mgr.IsTabDormant(bgTab.ID) {
		t.Fatalf("OpenBackgroundTab materialized eagerly: created=%d dormant=%v",
			ff.created.Load(), mgr.IsTabDormant(bgTab.ID))
	}

	if err := mgr.SelectTab(restored[0].ID); err != nil {
		t.Fatalf("SelectTab(0): %v", err)
	}
	if ff.created.Load() != 1 {
		t.Fatalf("after activating tab 0, created = %d, want 1", ff.created.Load())
	}
	if mgr.IsTabDormant(restored[0].ID) {
		t.Fatal("tab 0 still dormant after activation")
	}
	for _, id := range []string{restored[1].ID, restored[2].ID, bgTab.ID} {
		if !mgr.IsTabDormant(id) {
			t.Fatalf("background tab %s should still be dormant", id)
		}
	}
	if snap := bm.Snapshot(); snap.ActiveSessions != 1 || snap.ReservedScrollback != 4<<20 {
		t.Fatalf("unexpected budget after 1 activation: %+v", snap)
	}

	h0Raw, _ := mgr.SessionHandle(restored[0].ActivePaneID)
	h0 := h0Raw.(*fakeHandle)
	if err := mgr.SelectTab(restored[1].ID); err != nil {
		t.Fatalf("SelectTab(1): %v", err)
	}
	if ff.created.Load() != 2 {
		t.Fatalf("after activating tab 1, created = %d, want 2", ff.created.Load())
	}
	if vis, foc, _ := h0.state(); vis || foc {
		t.Fatalf("tab 0 handle not hidden/unfocused on switch: vis=%v foc=%v", vis, foc)
	}
	h1Raw, ok := mgr.SessionHandle(restored[1].ActivePaneID)
	if !ok {
		t.Fatal("tab 1 handle missing after activation")
	}
	if vis, foc, _ := h1Raw.(*fakeHandle).state(); !vis || !foc {
		t.Fatalf("tab 1 handle not visible/focused: vis=%v foc=%v", vis, foc)
	}

	if err := mgr.SelectTab(restored[0].ID); err != nil {
		t.Fatalf("re-SelectTab(0): %v", err)
	}
	if ff.created.Load() != 2 {
		t.Fatalf("re-selecting materialized tab called factory again: %d", ff.created.Load())
	}
}

func TestTabManagerRestoreAndActivateAndExportLayout(t *testing.T) {
	ff := newFakeFactory()
	mgr := NewTabManager(ff.make)
	defer func() { _ = mgr.CloseAll() }()

	layouts := []config.TabLayout{
		{Title: "One", Host: "local", Shell: "pwsh", CWD: `D:\one`},
		{Title: "Two", Host: "wsl", WSLDistro: "Ubuntu-24.04", Shell: "zsh", CWD: "/srv/two"},
		{Title: "Three", Host: "local", Shell: "cmd", CWD: `D:\three`},
	}
	tabs, err := mgr.RestoreAndActivate(context.Background(), layouts, 1)
	if err != nil {
		t.Fatalf("RestoreAndActivate: %v", err)
	}
	if ff.created.Load() != 1 {
		t.Fatalf("RestoreAndActivate created %d sessions, want 1", ff.created.Load())
	}
	if mgr.ActiveTabID() != tabs[1].ID {
		t.Fatalf("ActiveTabID = %q, want %q", mgr.ActiveTabID(), tabs[1].ID)
	}
	if !mgr.IsTabDormant(tabs[0].ID) || mgr.IsTabDormant(tabs[1].ID) || !mgr.IsTabDormant(tabs[2].ID) {
		t.Fatal("expected only active tab 1 materialized and tabs 0, 2 dormant")
	}

	exported := mgr.ExportLayout()
	if len(exported) != 3 {
		t.Fatalf("ExportLayout len = %d, want 3", len(exported))
	}
	for i := range layouts {
		if exported[i] != layouts[i] {
			t.Fatalf("ExportLayout[%d] = %+v, want %+v", i, exported[i], layouts[i])
		}
	}
}

func TestTabManagerUndoCloseBoundedAndCWDInheritance(t *testing.T) {
	ff := newFakeFactory()
	now := time.Date(2026, 12, 12, 5, 0, 0, 0, time.UTC)
	mgr := NewTabManager(ff.make, WithClock(func() time.Time { return now }))
	defer func() { _ = mgr.CloseAll() }()

	for i := range 25 {
		tab, err := mgr.OpenTabWithTitle(context.Background(), terminal.SessionLaunchSpec{
			Host:      terminal.HostWSL,
			WSLDistro: "Ubuntu-24.04",
			Shell:     terminal.ShellZsh,
			CWD:       fmt.Sprintf("/work/dir-%02d", i),
		}, fmt.Sprintf("tab-%02d", i))
		if err != nil {
			t.Fatalf("OpenTab %d: %v", i, err)
		}
		if i == 24 {
			mgr.HandleOSC7(tab.ActivePaneID, terminal.OSC7Event{Path: "/work/updated-24"})
		}
		if err := mgr.CloseTab(tab.ID); err != nil {
			t.Fatalf("CloseTab %d: %v", i, err)
		}
		now = now.Add(time.Second)
	}

	if mgr.UndoStack().Len() != DefaultMaxUndo || mgr.UndoStack().Cap() != DefaultMaxUndo {
		t.Fatalf("UndoStack len=%d cap=%d, want %d/%d",
			mgr.UndoStack().Len(), mgr.UndoStack().Cap(), DefaultMaxUndo, DefaultMaxUndo)
	}

	reopened, err := mgr.UndoCloseTab(context.Background())
	if err != nil {
		t.Fatalf("UndoCloseTab(1): %v", err)
	}
	if reopened.Title != "tab-24" || reopened.CWD != "/work/updated-24" ||
		reopened.Host != terminal.HostWSL || reopened.WSLDistro != "Ubuntu-24.04" {
		t.Fatalf("reopened tab-24 mismatch: %+v", reopened)
	}

	var lastTitle string
	for range 19 {
		tab, err := mgr.UndoCloseTab(context.Background())
		if err != nil {
			t.Fatalf("UndoCloseTab drain: %v", err)
		}
		lastTitle = tab.Title
		if err := mgr.CloseAll(); err != nil {
			t.Fatal(err)
		}
	}
	if lastTitle != "tab-05" {
		t.Fatalf("oldest retained undo tab = %q, want tab-05", lastTitle)
	}
	if _, err := mgr.UndoCloseTab(context.Background()); !errors.Is(err, ErrUndoStackEmpty) {
		t.Fatalf("UndoCloseTab on empty stack = %v, want ErrUndoStackEmpty", err)
	}
}

func TestTabManagerSplitCloseFocusOSC133AndGlobalCap(t *testing.T) {
	ff := newFakeFactory()
	bm := NewBudgetManager(terminal.BudgetConfig{
		PerTerminalScrollbackBytes: 4 << 20,
		GlobalScrollbackBytes:      64 << 20,
	})
	mgr := NewTabManager(ff.make, WithBudget(bm))
	defer func() { _ = mgr.CloseAll() }()

	tab, err := mgr.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host:  terminal.HostLocal,
		Shell: terminal.ShellPwsh,
		CWD:   `D:\dev\app`,
	})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	p1 := tab.ActivePaneID

	mgr.HandleOSC133(p1, terminal.OSC133Event{Kind: terminal.OSC133PromptStart})
	mgr.HandleOSC133(p1, terminal.OSC133Event{Kind: terminal.OSC133CommandStart})
	mgr.HandleOSC133(p1, terminal.OSC133Event{Kind: terminal.OSC133CommandExecuted})
	ps, ok := mgr.PanePrompt(p1)
	if !ok || ps.Phase != PromptPhaseRunning || !ps.Running || ps.PromptCount != 1 || ps.CommandCount != 1 {
		t.Fatalf("unexpected running prompt state: %+v", ps)
	}
	exitCode := 42
	mgr.HandleOSC133(p1, terminal.OSC133Event{Kind: terminal.OSC133CommandFinished, ExitCode: &exitCode})
	ps, _ = mgr.PanePrompt(p1)
	if ps.Phase != PromptPhaseFinished || ps.Running || ps.LastExitCode == nil || *ps.LastExitCode != 42 {
		t.Fatalf("unexpected finished prompt state: %+v", ps)
	}
	snap, _ := mgr.Tab(tab.ID)
	if snap.LastExitCode == nil || *snap.LastExitCode != 42 || snap.Running {
		t.Fatalf("TabState did not reflect OSC 133 exit code: %+v", snap)
	}

	mgr.HandleOSC7(p1, terminal.OSC7Event{Path: `D:\dev\app\sub`})
	splitSnap, err := mgr.SplitPane(context.Background(), p1, terminal.SplitHorizontal, terminal.SessionLaunchSpec{})
	if err != nil {
		t.Fatalf("SplitPane: %v", err)
	}
	p2 := splitSnap.ActivePaneID
	if p2 == p1 || splitSnap.CWD != `D:\dev\app\sub` || splitSnap.Host != terminal.HostLocal {
		t.Fatalf("split pane did not inherit CWD/Host: p1=%s p2=%s snap=%+v", p1, p2, splitSnap)
	}

	moved, err := mgr.FocusDirection(FocusLeft)
	if err != nil || moved != p1 {
		t.Fatalf("FocusDirection(Left) = (%q, %v), want %q", moved, err, p1)
	}
	h1Raw, _ := mgr.SessionHandle(p1)
	h2Raw, _ := mgr.SessionHandle(p2)
	if _, foc1, _ := h1Raw.(*fakeHandle).state(); !foc1 {
		t.Fatal("p1 should be focused after FocusLeft")
	}
	if _, foc2, _ := h2Raw.(*fakeHandle).state(); foc2 {
		t.Fatal("p2 should be unfocused after FocusLeft")
	}

	var extraTabs []string
	for i := range 14 {
		et, err := mgr.OpenTab(context.Background(), terminal.SessionLaunchSpec{
			Host: terminal.HostLocal,
			CWD:  fmt.Sprintf(`D:\dev\t-%d`, i),
		})
		if err != nil {
			t.Fatalf("OpenTab extra %d: %v", i, err)
		}
		extraTabs = append(extraTabs, et.ID)
	}
	if snap := bm.Snapshot(); snap.ReservedScrollback != 64<<20 || snap.ActiveSessions != 16 {
		t.Fatalf("expected saturated 64 MiB budget, got %+v", snap)
	}

	beforeCreate := ff.created.Load()
	if _, err := mgr.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostLocal}); !errors.Is(err, terminal.ErrBudgetExceeded) {
		t.Fatalf("17th OpenTab err = %v, want ErrBudgetExceeded", err)
	}
	if ff.created.Load() != beforeCreate {
		t.Fatal("factory was invoked despite global scrollback budget exceeded")
	}

	if err := mgr.ClosePane(p2); err != nil {
		t.Fatalf("ClosePane(p2): %v", err)
	}
	if _, _, closed := h2Raw.(*fakeHandle).state(); !closed {
		t.Fatal("p2 handle was not closed")
	}
	if bm.Remaining() != 4<<20 {
		t.Fatalf("Remaining after ClosePane = %d, want 4 MiB", bm.Remaining())
	}

	if _, err := mgr.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostLocal}); err != nil {
		t.Fatalf("OpenTab after ClosePane release failed: %v", err)
	}
	_ = extraTabs
}

func TestTabManagerPreservesEarlyEventsDuringOpenAndSplit(t *testing.T) {
	var mgr *TabManager
	failNext := false
	earlyExit := 9

	factory := func(_ context.Context, spec terminal.SessionLaunchSpec) (terminal.SessionHandle, error) {
		sid := spec.SessionID
		if !mgr.HandleOSC7(sid, terminal.OSC7Event{Path: "/early/" + sid}) {
			t.Errorf("HandleOSC7(%s) returned false during materialization", sid)
		}
		if !mgr.HandleTitle(sid, "early-title-"+sid) {
			t.Errorf("HandleTitle(%s) returned false during materialization", sid)
		}
		if !mgr.HandleOSC133(sid, terminal.OSC133Event{Kind: terminal.OSC133PromptStart}) {
			t.Errorf("HandleOSC133(A, %s) returned false during materialization", sid)
		}
		if !mgr.HandleOSC133(sid, terminal.OSC133Event{
			Kind:     terminal.OSC133CommandFinished,
			ExitCode: &earlyExit,
		}) {
			t.Errorf("HandleOSC133(D, %s) returned false during materialization", sid)
		}
		if failNext {
			return nil, errors.New("injected startup failure")
		}
		return &fakeHandle{id: sid, spec: spec}, nil
	}

	mgr = NewTabManager(factory)
	defer func() { _ = mgr.CloseAll() }()

	tab, err := mgr.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostWSL})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	sid1 := tab.Root.SessionID
	if tab.CWD != "/early/"+sid1 || tab.Title != "early-title-"+sid1 {
		t.Fatalf("OpenTab dropped early CWD/Title: %+v", tab)
	}
	if tab.LastExitCode == nil || *tab.LastExitCode != 9 {
		t.Fatalf("OpenTab dropped early OSC 133 exit code: %+v", tab)
	}
	ps1, ok := mgr.PanePrompt(tab.ActivePaneID)
	if !ok || ps1.PromptCount != 1 || ps1.Phase != PromptPhaseFinished || ps1.CWD != "/early/"+sid1 {
		t.Fatalf("unexpected OpenTab PanePrompt: %+v", ps1)
	}

	splitTab, err := mgr.SplitPane(
		context.Background(),
		tab.ActivePaneID,
		terminal.SplitHorizontal,
		terminal.SessionLaunchSpec{},
	)
	if err != nil {
		t.Fatalf("SplitPane: %v", err)
	}
	p2 := splitTab.ActivePaneID
	ps2, ok := mgr.PanePrompt(p2)
	if !ok || ps2.Phase != PromptPhaseFinished || ps2.PromptCount != 1 ||
		ps2.LastExitCode == nil || *ps2.LastExitCode != 9 ||
		ps2.CWD != "/early/"+ps2.SessionID || ps2.Title != "early-title-"+ps2.SessionID {
		t.Fatalf("SplitPane dropped early events: %+v", ps2)
	}

	failNext = true
	if _, err := mgr.OpenTab(context.Background(), terminal.SessionLaunchSpec{Host: terminal.HostLocal}); err == nil {
		t.Fatal("expected injected factory error")
	}
	mgr.mu.RLock()
	pendingLen := len(mgr.pending)
	mgr.mu.RUnlock()
	if pendingLen != 0 {
		t.Fatalf("pending map leaked %d entries after failed OpenTab", pendingLen)
	}
	if mgr.HandleOSC7("unknown-session", terminal.OSC7Event{Path: "/nope"}) {
		t.Fatal("unknown session ID should return false")
	}
}

func TestTabManagerPlacementAndUndoCloseConfig(t *testing.T) {
	ctx := context.Background()
	ff := newFakeFactory()
	mgr := NewTabManager(ff.make)
	t1, err := mgr.OpenTabWithTitle(ctx, terminal.SessionLaunchSpec{}, "t1")
	if err != nil {
		t.Fatalf("OpenTab t1: %v", err)
	}
	t2, err := mgr.OpenTabWithTitle(ctx, terminal.SessionLaunchSpec{}, "t2")
	if err != nil {
		t.Fatalf("OpenTab t2: %v", err)
	}
	if err := mgr.SelectTab(t1.ID); err != nil {
		t.Fatalf("SelectTab t1: %v", err)
	}
	mgr.SetNewTabAfterCurrent(true)
	t3, err := mgr.OpenTabWithTitle(ctx, terminal.SessionLaunchSpec{}, "t3")
	if err != nil {
		t.Fatalf("OpenTab t3: %v", err)
	}
	tabs := mgr.Tabs()
	if len(tabs) != 3 || tabs[0].ID != t1.ID || tabs[1].ID != t3.ID || tabs[2].ID != t2.ID {
		t.Fatalf("expected [t1, t3, t2] after insertAfterCurrent, got %+v", tabs)
	}

	mgr.SetUndoCloseConfig(false, 5)
	if mgr.UndoStack().Cap() != 5 {
		t.Fatalf("UndoStack.Cap = %d, want 5", mgr.UndoStack().Cap())
	}
	if err := mgr.CloseTab(t3.ID); err != nil {
		t.Fatalf("CloseTab t3: %v", err)
	}
	if _, err := mgr.UndoCloseTab(ctx); !errors.Is(err, ErrUndoStackEmpty) {
		t.Fatalf("UndoCloseTab while disabled = %v, want ErrUndoStackEmpty", err)
	}
}

func TestTabManagerPaneLiveEnvAndLaunchSpec(t *testing.T) {
	ctx := context.Background()
	var mgr *TabManager
	factory := func(_ context.Context, spec terminal.SessionLaunchSpec) (terminal.SessionHandle, error) {
		if !mgr.HandleEnv(spec.SessionID, map[string]string{"VIRTUAL_ENV": "/early/.venv"}) {
			t.Errorf("HandleEnv(%s) returned false during materialization", spec.SessionID)
		}
		return &fakeHandle{id: spec.SessionID, spec: spec}, nil
	}
	mgr = NewTabManager(factory)
	defer func() { _ = mgr.CloseAll() }()

	tab, err := mgr.OpenTab(ctx, terminal.SessionLaunchSpec{
		Host:      terminal.HostWSL,
		WSLDistro: "Ubuntu-24.04",
		Shell:     terminal.ShellZsh,
		CWD:       "/work/init",
		Env:       []string{"FOO=bar"},
	})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	p1 := tab.ActivePaneID

	if got := mgr.PaneLiveEnv(p1); got["VIRTUAL_ENV"] != "/early/.venv" || len(got) != 1 {
		t.Fatalf("early PaneLiveEnv = %+v, want VIRTUAL_ENV=/early/.venv", got)
	}

	input := map[string]string{"CONDA_DEFAULT_ENV": "py312", "UV_PYTHON": "3.12"}
	if !mgr.HandleEnv(p1, input) {
		t.Fatal("HandleEnv(p1) returned false")
	}
	input["CONDA_DEFAULT_ENV"] = "mutated"

	got := mgr.PaneLiveEnv(p1)
	if got["CONDA_DEFAULT_ENV"] != "py312" || got["UV_PYTHON"] != "3.12" || len(got) != 2 {
		t.Fatalf("PaneLiveEnv after write = %+v, want py312 + 3.12", got)
	}
	got["CONDA_DEFAULT_ENV"] = "caller-mutated"
	if again := mgr.PaneLiveEnv(p1); again["CONDA_DEFAULT_ENV"] != "py312" {
		t.Fatalf("PaneLiveEnv did not clone on read: %+v", again)
	}

	if !mgr.HandleEnv(p1, map[string]string{}) {
		t.Fatal("HandleEnv clear returned false")
	}
	if cleared := mgr.PaneLiveEnv(p1); cleared != nil {
		t.Fatalf("PaneLiveEnv after clear = %+v, want nil", cleared)
	}

	mgr.HandleOSC7(p1, terminal.OSC7Event{Path: "/work/updated"})
	spec, ok := mgr.PaneLaunchSpec(p1)
	if !ok {
		t.Fatal("PaneLaunchSpec(p1) returned false")
	}
	if spec.Host != terminal.HostWSL || spec.WSLDistro != "Ubuntu-24.04" ||
		spec.Shell != terminal.ShellZsh || spec.CWD != "/work/updated" ||
		len(spec.Env) != 1 || spec.Env[0] != "FOO=bar" {
		t.Fatalf("unexpected PaneLaunchSpec: %+v", spec)
	}
	spec.Env[0] = "MUTATED=1"
	specAgain, _ := mgr.PaneLaunchSpec(p1)
	if specAgain.Env[0] != "FOO=bar" {
		t.Fatalf("PaneLaunchSpec did not clone Env: %+v", specAgain.Env)
	}

	if mgr.PaneLiveEnv("missing") != nil {
		t.Fatal("expected nil PaneLiveEnv for missing pane")
	}
	if _, ok := mgr.PaneLaunchSpec("missing"); ok {
		t.Fatal("expected false PaneLaunchSpec for missing pane")
	}
}

func TestTabManagerFinishedCountAndCloseTabActivationErrorNotifies(t *testing.T) {
	ctx := context.Background()
	var structureEvents atomic.Int32
	failNext := false
	mgr := NewTabManager(
		func(_ context.Context, spec terminal.SessionLaunchSpec) (terminal.SessionHandle, error) {
			if failNext {
				return nil, errors.New("dormant activation boom")
			}
			return &fakeHandle{id: spec.SessionID, spec: spec}, nil
		},
		WithChangeListener(func(kind ChangeKind) {
			if kind == ChangeStructure {
				structureEvents.Add(1)
			}
		}),
	)
	defer func() { _ = mgr.CloseAll() }()

	tabA, err := mgr.OpenTab(ctx, terminal.SessionLaunchSpec{Host: terminal.HostLocal, CWD: "/a"})
	if err != nil {
		t.Fatalf("OpenTab A: %v", err)
	}
	pA := tabA.ActivePaneID
	exit0 := 0
	exit2 := 2
	mgr.HandleOSC133(pA, terminal.OSC133Event{Kind: terminal.OSC133CommandExecuted})
	mgr.HandleOSC133(pA, terminal.OSC133Event{Kind: terminal.OSC133CommandFinished, ExitCode: &exit0})
	mgr.HandleOSC133(pA, terminal.OSC133Event{Kind: terminal.OSC133PromptStart})
	mgr.HandleOSC133(pA, terminal.OSC133Event{Kind: terminal.OSC133CommandStart})
	ps, ok := mgr.PanePrompt(pA)
	if !ok || ps.Phase != PromptPhaseInput || ps.FinishedCount != 1 {
		t.Fatalf("after 133;D+A+B prompt state = %+v, want phase=input finished_count=1", ps)
	}
	mgr.HandleOSC133(pA, terminal.OSC133Event{Kind: terminal.OSC133CommandExecuted})
	mgr.HandleOSC133(pA, terminal.OSC133Event{Kind: terminal.OSC133CommandFinished, ExitCode: &exit2})
	ps, _ = mgr.PanePrompt(pA)
	if ps.FinishedCount != 2 || ps.LastExitCode == nil || *ps.LastExitCode != 2 {
		t.Fatalf("after second 133;D prompt state = %+v, want finished_count=2 exit=2", ps)
	}

	if _, err := mgr.OpenBackgroundTab(terminal.SessionLaunchSpec{Host: terminal.HostLocal, CWD: "/b"}, "B"); err != nil {
		t.Fatalf("OpenBackgroundTab B: %v", err)
	}
	beforeStruct := structureEvents.Load()
	failNext = true
	if err := mgr.CloseTab(tabA.ID); err == nil {
		t.Fatal("expected CloseTab to return dormant activation error")
	}
	if structureEvents.Load() <= beforeStruct {
		t.Fatalf("CloseTab did not emit ChangeStructure on dormant activation failure (before=%d after=%d)",
			beforeStruct, structureEvents.Load())
	}
	if mgr.ActiveTabID() != "" {
		t.Fatalf("ActiveTabID = %q after failed next-tab activation, want empty", mgr.ActiveTabID())
	}
	if _, exists := mgr.Tab(tabA.ID); exists {
		t.Fatalf("closed tab %q still indexed after CloseTab", tabA.ID)
	}
}

func TestSplitPaneInheritsSSHCommandWSLGITBashCMDAndTargetCWD(t *testing.T) {
	ctx := context.Background()
	ff := newFakeFactory()
	mgr := NewTabManager(ff.make)
	defer func() { _ = mgr.CloseAll() }()

	sshTab, err := mgr.OpenTab(ctx, terminal.SessionLaunchSpec{
		Host: terminal.HostLocal,
		SSH: &terminal.SSHSpec{
			Host:      "prod.example.com",
			User:      "ops",
			Port:      2222,
			RemoteDir: "/srv/app",
			ExtraArgs: []string{"-A", "-o", "ServerAliveInterval=30"},
		},
	})
	if err != nil {
		t.Fatalf("OpenTab ssh: %v", err)
	}
	sshSplit, err := mgr.SplitPane(ctx, sshTab.ActivePaneID, terminal.SplitHorizontal, terminal.SessionLaunchSpec{})
	if err != nil {
		t.Fatalf("SplitPane ssh: %v", err)
	}
	sshChild, ok := mgr.PaneLaunchSpec(sshSplit.ActivePaneID)
	if !ok || sshChild.SSH == nil || sshChild.SSH.Host != "prod.example.com" ||
		sshChild.SSH.User != "ops" || sshChild.SSH.Port != 2222 || sshChild.SSH.RemoteDir != "/srv/app" ||
		len(sshChild.SSH.ExtraArgs) != 3 || sshChild.SSH.ExtraArgs[0] != "-A" {
		t.Fatalf("SSH split did not inherit SSHSpec: ok=%v spec=%+v", ok, sshChild)
	}
	sshChild.SSH.ExtraArgs[0] = "-MUTATED"
	sshParent, _ := mgr.PaneLaunchSpec(sshTab.ActivePaneID)
	if sshParent.SSH.ExtraArgs[0] != "-A" {
		t.Fatalf("SSH split aliased parent ExtraArgs: %+v", sshParent.SSH.ExtraArgs)
	}
	explicitLocal, err := mgr.SplitPane(ctx, sshTab.ActivePaneID, terminal.SplitVertical, terminal.SessionLaunchSpec{
		Host:  terminal.HostLocal,
		Shell: terminal.ShellPwsh,
	})
	if err != nil {
		t.Fatalf("SplitPane ssh with explicit local override: %v", err)
	}
	localChild, _ := mgr.PaneLaunchSpec(explicitLocal.ActivePaneID)
	if localChild.SSH != nil || localChild.Shell != terminal.ShellPwsh {
		t.Fatalf("explicit local split wrongly inherited SSH: %+v", localChild)
	}

	wslTab, err := mgr.OpenTab(ctx, terminal.SessionLaunchSpec{
		Host:      terminal.HostWSL,
		WSLDistro: "Ubuntu-24.04",
		Shell:     terminal.ShellBash,
		CWD:       "/home/dev",
	})
	if err != nil {
		t.Fatalf("OpenTab wsl: %v", err)
	}
	wslPane1 := wslTab.ActivePaneID
	mgr.HandleOSC7(wslPane1, terminal.OSC7Event{Path: "/home/dev/project-a"})
	wslSplit, err := mgr.SplitPane(ctx, wslPane1, terminal.SplitHorizontal, terminal.SessionLaunchSpec{})
	if err != nil {
		t.Fatalf("SplitPane wsl: %v", err)
	}
	wslPane2 := wslSplit.ActivePaneID
	wslSpec2, _ := mgr.PaneLaunchSpec(wslPane2)
	if wslSpec2.Host != terminal.HostWSL || wslSpec2.WSLDistro != "Ubuntu-24.04" ||
		wslSpec2.Shell != terminal.ShellBash || wslSpec2.CWD != "/home/dev/project-a" {
		t.Fatalf("WSL split mismatch: %+v", wslSpec2)
	}
	mgr.HandleOSC7(wslPane2, terminal.OSC7Event{Path: "/home/dev/project-b"})
	inactiveSplit, err := mgr.SplitPane(ctx, wslPane1, terminal.SplitVertical, terminal.SessionLaunchSpec{})
	if err != nil {
		t.Fatalf("SplitPane inactive wslPane1: %v", err)
	}
	inactiveChild, _ := mgr.PaneLaunchSpec(inactiveSplit.ActivePaneID)
	if inactiveChild.Host != terminal.HostWSL || inactiveChild.WSLDistro != "Ubuntu-24.04" ||
		inactiveChild.CWD != "/home/dev/project-a" {
		t.Fatalf("inactive pane split did not inherit target pane CWD: %+v", inactiveChild)
	}
	overrideSplit, err := mgr.SplitPane(ctx, wslPane1, terminal.SplitHorizontal, terminal.SessionLaunchSpec{
		CWD: "/tmp/custom",
	})
	if err != nil {
		t.Fatalf("SplitPane override CWD: %v", err)
	}
	overrideChild, _ := mgr.PaneLaunchSpec(overrideSplit.ActivePaneID)
	if overrideChild.Host != terminal.HostWSL || overrideChild.WSLDistro != "Ubuntu-24.04" ||
		overrideChild.Shell != terminal.ShellBash || overrideChild.CWD != "/tmp/custom" {
		t.Fatalf("override-CWD split mismatch: %+v", overrideChild)
	}

	gitBashTab, err := mgr.OpenTab(ctx, terminal.SessionLaunchSpec{
		Host:    terminal.HostLocal,
		Shell:   terminal.ShellBash,
		Command: []string{`C:\Git\bin\bash.exe`, "--login", "-i"},
		CWD:     `D:\repo`,
	})
	if err != nil {
		t.Fatalf("OpenTab git bash: %v", err)
	}
	gbSplit, err := mgr.SplitPane(ctx, gitBashTab.ActivePaneID, terminal.SplitHorizontal, terminal.SessionLaunchSpec{})
	if err != nil {
		t.Fatalf("SplitPane git bash: %v", err)
	}
	gbChild, _ := mgr.PaneLaunchSpec(gbSplit.ActivePaneID)
	if gbChild.Shell != terminal.ShellBash || len(gbChild.Command) != 3 ||
		gbChild.Command[0] != `C:\Git\bin\bash.exe` || gbChild.CWD != `D:\repo` {
		t.Fatalf("Git Bash split mismatch: %+v", gbChild)
	}
	gbChild.Command[0] = "MUTATED"
	gbParent, _ := mgr.PaneLaunchSpec(gitBashTab.ActivePaneID)
	if gbParent.Command[0] != `C:\Git\bin\bash.exe` {
		t.Fatalf("Git Bash split aliased parent Command: %+v", gbParent.Command)
	}

	cmdTab, err := mgr.OpenTab(ctx, terminal.SessionLaunchSpec{
		Host:    terminal.HostLocal,
		Shell:   terminal.ShellCmd,
		Command: []string{`C:\Windows\System32\cmd.exe`},
		CWD:     `D:\cmd`,
	})
	if err != nil {
		t.Fatalf("OpenTab cmd: %v", err)
	}
	cmdSplit, err := mgr.SplitPane(ctx, cmdTab.ActivePaneID, terminal.SplitVertical, terminal.SessionLaunchSpec{})
	if err != nil {
		t.Fatalf("SplitPane cmd: %v", err)
	}
	cmdChild, _ := mgr.PaneLaunchSpec(cmdSplit.ActivePaneID)
	if cmdChild.Shell != terminal.ShellCmd || len(cmdChild.Command) != 1 ||
		cmdChild.Command[0] != `C:\Windows\System32\cmd.exe` || cmdChild.CWD != `D:\cmd` {
		t.Fatalf("CMD split mismatch: %+v", cmdChild)
	}
}

func TestRestoredAndUndoCloseTabsKeepDynamicTitlesUnlessExplicit(t *testing.T) {
	ctx := context.Background()
	ff := newFakeFactory()
	mgr := NewTabManager(ff.make)
	defer func() { _ = mgr.CloseAll() }()

	restored, err := mgr.RestoreTabs([]config.TabLayout{{
		Title: "old-dir",
		Host:  string(terminal.HostLocal),
		Shell: string(terminal.ShellBash),
		CWD:   "/work/old-dir",
	}})
	if err != nil || len(restored) != 1 {
		t.Fatalf("RestoreTabs: (%+v, %v)", restored, err)
	}
	if restored[0].Title != "old-dir" || mgr.IsTabTitleExplicit(restored[0].ID) {
		t.Fatalf("restored tab should keep display title with explicit=false: title=%q explicit=%v",
			restored[0].Title, mgr.IsTabTitleExplicit(restored[0].ID))
	}
	if err := mgr.SelectTab(restored[0].ID); err != nil {
		t.Fatalf("SelectTab restored: %v", err)
	}
	mgr.HandleOSC7(restored[0].ActivePaneID, terminal.OSC7Event{Path: "/work/new-dir"})
	got, _ := mgr.Tab(restored[0].ID)
	if got.Title != "new-dir" {
		t.Fatalf("restored tab title did not update on OSC 7: got %q, want new-dir", got.Title)
	}
	mgr.HandleTitle(restored[0].ActivePaneID, "nvim main.go")
	got, _ = mgr.Tab(restored[0].ID)
	if got.Title != "nvim main.go" {
		t.Fatalf("restored tab title did not update on OSC 0/2: got %q, want nvim main.go", got.Title)
	}

	autoTab, err := mgr.OpenTab(ctx, terminal.SessionLaunchSpec{Host: terminal.HostLocal, CWD: "/work/alpha"})
	if err != nil {
		t.Fatalf("OpenTab auto: %v", err)
	}
	if mgr.IsTabTitleExplicit(autoTab.ID) {
		t.Fatal("OpenTab auto title must not be explicit")
	}
	if err := mgr.CloseTab(autoTab.ID); err != nil {
		t.Fatalf("CloseTab auto: %v", err)
	}
	reopenedAuto, err := mgr.UndoCloseTab(ctx)
	if err != nil {
		t.Fatalf("UndoCloseTab auto: %v", err)
	}
	if reopenedAuto.Title != "alpha" || mgr.IsTabTitleExplicit(reopenedAuto.ID) {
		t.Fatalf("UndoCloseTab auto froze explicit title: title=%q explicit=%v",
			reopenedAuto.Title, mgr.IsTabTitleExplicit(reopenedAuto.ID))
	}
	mgr.HandleOSC7(reopenedAuto.ActivePaneID, terminal.OSC7Event{Path: "/work/beta"})
	got, _ = mgr.Tab(reopenedAuto.ID)
	if got.Title != "beta" {
		t.Fatalf("UndoCloseTab auto did not update on OSC 7: got %q, want beta", got.Title)
	}
	mgr.HandleTitle(reopenedAuto.ActivePaneID, "htop")
	got, _ = mgr.Tab(reopenedAuto.ID)
	if got.Title != "htop" {
		t.Fatalf("UndoCloseTab auto did not update on OSC 0/2: got %q, want htop", got.Title)
	}

	pinnedTab, err := mgr.OpenTabWithTitle(ctx, terminal.SessionLaunchSpec{Host: terminal.HostLocal, CWD: "/work/a"}, "Pinned")
	if err != nil {
		t.Fatalf("OpenTabWithTitle pinned: %v", err)
	}
	if !mgr.IsTabTitleExplicit(pinnedTab.ID) {
		t.Fatal("OpenTabWithTitle must mark title explicit")
	}
	if err := mgr.CloseTab(pinnedTab.ID); err != nil {
		t.Fatalf("CloseTab pinned: %v", err)
	}
	reopenedPinned, err := mgr.UndoCloseTab(ctx)
	if err != nil {
		t.Fatalf("UndoCloseTab pinned: %v", err)
	}
	if reopenedPinned.Title != "Pinned" || !mgr.IsTabTitleExplicit(reopenedPinned.ID) {
		t.Fatalf("UndoCloseTab pinned lost explicit flag: title=%q explicit=%v",
			reopenedPinned.Title, mgr.IsTabTitleExplicit(reopenedPinned.ID))
	}
	mgr.HandleOSC7(reopenedPinned.ActivePaneID, terminal.OSC7Event{Path: "/work/other"})
	mgr.HandleTitle(reopenedPinned.ActivePaneID, "ignored")
	got, _ = mgr.Tab(reopenedPinned.ID)
	if got.Title != "Pinned" {
		t.Fatalf("explicitly titled tab changed after UndoCloseTab: got %q, want Pinned", got.Title)
	}
}

func TestSplitTreeAndManagerSwapPaneSibling(t *testing.T) {
	ctx := context.Background()
	tree := NewSplitTree("p1", "s1")
	if nodeID, ratio, err := tree.SwapSibling("p1"); err != nil || nodeID != "" || ratio != 0 {
		t.Fatalf("SwapSibling single pane = (%q, %.2f, %v), want (\"\", 0, nil)", nodeID, ratio, err)
	}
	if _, _, err := tree.SwapSibling("missing"); !errors.Is(err, ErrPaneNotFound) {
		t.Fatalf("SwapSibling missing pane err = %v, want ErrPaneNotFound", err)
	}

	if err := tree.Split("p1", terminal.SplitHorizontal, "sp1", "p2", "s2", 0.5); err != nil {
		t.Fatalf("Split horizontal: %v", err)
	}
	splitNodeID := tree.Root().ID
	if err := tree.Resize(splitNodeID, 0.35); err != nil {
		t.Fatalf("Resize: %v", err)
	}
	gotNodeID, gotRatio, err := tree.SwapSibling("p1")
	if err != nil {
		t.Fatalf("SwapSibling horizontal: %v", err)
	}
	if gotNodeID != splitNodeID || math.Abs(float64(gotRatio-0.65)) > 0.001 {
		t.Fatalf("SwapSibling horizontal = (%q, %.3f), want (%q, 0.65)", gotNodeID, gotRatio, splitNodeID)
	}
	root := tree.Root()
	if root.First.ID != "p2" || root.Second.ID != "p1" {
		t.Fatalf("horizontal swap order = (%q, %q), want (p2, p1)", root.First.ID, root.Second.ID)
	}

	if err := tree.Split("p1", terminal.SplitVertical, "sp2", "p3", "s3", 0.5); err != nil {
		t.Fatalf("Split vertical: %v", err)
	}
	vertNode := tree.Root().Second
	if vertNode.First.ID != "p1" || vertNode.Second.ID != "p3" {
		t.Fatalf("vertical initial order = (%q, %q), want (p1, p3)", vertNode.First.ID, vertNode.Second.ID)
	}
	if err := tree.Resize(vertNode.ID, 0.4); err != nil {
		t.Fatalf("Resize vertical: %v", err)
	}
	vNodeID, vRatio, err := tree.SwapSibling("p3")
	if err != nil {
		t.Fatalf("SwapSibling vertical: %v", err)
	}
	if vNodeID != vertNode.ID || math.Abs(float64(vRatio-0.6)) > 0.001 {
		t.Fatalf("SwapSibling vertical = (%q, %.3f), want (%q, 0.6)", vNodeID, vRatio, vertNode.ID)
	}
	vertAfter := tree.Root().Second
	if vertAfter.First.ID != "p3" || vertAfter.Second.ID != "p1" {
		t.Fatalf("vertical swap order = (%q, %q), want (p3, p1)", vertAfter.First.ID, vertAfter.Second.ID)
	}

	var structureChanges int
	ff := newFakeFactory()
	mgr := NewTabManager(ff.make, WithChangeListener(func(kind ChangeKind) {
		if kind == ChangeStructure {
			structureChanges++
		}
	}))
	defer func() { _ = mgr.CloseAll() }()

	tab, err := mgr.OpenTab(ctx, terminal.SessionLaunchSpec{Host: terminal.HostLocal})
	if err != nil {
		t.Fatalf("OpenTab: %v", err)
	}
	p1 := tab.ActivePaneID
	if nodeID, ratio, err := mgr.SwapPaneSibling(p1); err != nil || nodeID != "" || ratio != 0 {
		t.Fatalf("SwapPaneSibling single pane = (%q, %.2f, %v), want (\"\", 0, nil)", nodeID, ratio, err)
	}
	tab, err = mgr.SplitPane(ctx, p1, terminal.SplitVertical, terminal.SessionLaunchSpec{})
	if err != nil {
		t.Fatalf("SplitPane vertical: %v", err)
	}
	p2 := tab.ActivePaneID
	beforeChanges := structureChanges
	if _, _, err := mgr.SwapPaneSibling(p2); err != nil {
		t.Fatalf("SwapPaneSibling: %v", err)
	}
	if structureChanges <= beforeChanges {
		t.Fatal("SwapPaneSibling must emit ChangeStructure")
	}
	gotTab, _ := mgr.Tab(tab.ID)
	if gotTab.Root.First.ID != p2 || gotTab.Root.Second.ID != p1 {
		t.Fatalf("TabManager swapped root order = (%q, %q), want (%q, %q)",
			gotTab.Root.First.ID, gotTab.Root.Second.ID, p2, p1)
	}
}
