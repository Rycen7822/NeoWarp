package terminal

import "testing"

func TestDefaultBudgetConfigInvariants(t *testing.T) {
	cfg := DefaultBudgetConfig()
	if cfg.PerTerminalScrollbackBytes != 4<<20 {
		t.Fatalf("expected 4 MiB per-terminal scrollback, got %d", cfg.PerTerminalScrollbackBytes)
	}
	if cfg.GlobalScrollbackBytes != 256<<20 {
		t.Fatalf("expected 256 MiB global scrollback, got %d", cfg.GlobalScrollbackBytes)
	}
	if cfg.ImageLimitBytes != -1 {
		t.Fatalf("expected ImageLimitBytes == -1 (disabled), got %d", cfg.ImageLimitBytes)
	}
	if cfg.InputQueueBytes != 1<<20 {
		t.Fatalf("expected 1 MiB input queue cap, got %d", cfg.InputQueueBytes)
	}
	if cfg.QueryQueueBytes != 64<<10 {
		t.Fatalf("expected 64 KiB reserved query queue cap, got %d", cfg.QueryQueueBytes)
	}
}

func TestShellKindAndHostTargetValidation(t *testing.T) {
	for _, s := range []ShellKind{ShellPwsh, ShellBash, ShellZsh, ShellFish, ShellCmd, ShellSh} {
		if !s.Valid() {
			t.Fatalf("expected ShellKind %q to be valid", s)
		}
	}
	if ShellUnknown.Valid() || ShellKind("tcsh").Valid() {
		t.Fatal("expected unknown ShellKind values to be rejected")
	}

	if !HostLocal.Valid() || !HostWSL.Valid() {
		t.Fatal("expected HostLocal and HostWSL to be valid")
	}
	if HostTarget("").Valid() || HostTarget("remote").Valid() {
		t.Fatal("expected unknown HostTarget values to be rejected")
	}
}

func TestPaneNodeIsLeaf(t *testing.T) {
	var nilNode *PaneNode
	if nilNode.IsLeaf() {
		t.Fatal("nil PaneNode must not report IsLeaf")
	}
	leaf := &PaneNode{ID: "p1", SessionID: "s1"}
	if !leaf.IsLeaf() {
		t.Fatal("leaf PaneNode must report IsLeaf")
	}
	split := &PaneNode{
		ID:        "n1",
		Direction: SplitHorizontal,
		Ratio:     0.5,
		First:     leaf,
		Second:    &PaneNode{ID: "p2", SessionID: "s2"},
	}
	if split.IsLeaf() {
		t.Fatal("split PaneNode must not report IsLeaf")
	}
}
