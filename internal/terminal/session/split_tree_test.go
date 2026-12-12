package session

import (
	"encoding/json"
	"errors"
	"math"
	"testing"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/terminal"
)

func TestSplitTreeSplitClosePromoteAndRatioClamp(t *testing.T) {
	tree := NewSplitTree("p1", "s1")
	if tree.LeafCount() != 1 || tree.ActivePaneID() != "p1" {
		t.Fatalf("initial tree leafCount=%d active=%q", tree.LeafCount(), tree.ActivePaneID())
	}

	// Horizontal split: p1 (left) | p2 (right), ratio clamped from 0.01 -> 0.1.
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

	// Resize clamps > 0.9 to 0.9, < 0.1 to 0.1, NaN to 0.5, valid value kept.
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

	// Vertical split on p2: p2 (top) / p3 (bottom).
	if err := tree.Split("p2", terminal.SplitVertical, "n2", "p3", "s3", 0.5); err != nil {
		t.Fatalf("Split vertical: %v", err)
	}
	if tree.LeafCount() != 3 || tree.ActivePaneID() != "p3" {
		t.Fatalf("after V split active=%q leaves=%d", tree.ActivePaneID(), tree.LeafCount())
	}

	// Close p3 -> promotes sibling p2 into n1.Second and moves focus to p2.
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

	// Close p1 (left) -> promotes p2 to root.
	sid, promoted, empty, err = tree.Close("p1")
	if err != nil || sid != "s1" || !promoted || empty {
		t.Fatalf("Close(p1) = (%q, %v, %v, %v)", sid, promoted, empty, err)
	}
	root := tree.Root()
	if root == nil || !root.IsLeaf() || root.ID != "p2" || tree.ActivePaneID() != "p2" {
		t.Fatalf("expected p2 promoted to root, got root=%+v active=%q", root, tree.ActivePaneID())
	}

	// Close last pane p2 -> tree becomes empty.
	sid, promoted, empty, err = tree.Close("p2")
	if err != nil || sid != "s2" || promoted || !empty || !tree.IsEmpty() {
		t.Fatalf("Close(p2) = (%q, %v, %v, %v) isEmpty=%v", sid, promoted, empty, err, tree.IsEmpty())
	}

	// Error paths.
	if err := tree.Split("p1", terminal.SplitHorizontal, "n", "p", "s", 0.5); !errors.Is(err, ErrEmptySplitTree) {
		t.Fatalf("Split on empty tree err = %v, want ErrEmptySplitTree", err)
	}
}

func TestSplitTreeFocusNavigation(t *testing.T) {
	// Build a 3-pane layout:
	// +------+------+
	// |      |  p2  |
	// |  p1  +------+
	// |      |  p3  |
	// +------+------+
	tree := NewSplitTree("p1", "s1")
	if err := tree.Split("p1", terminal.SplitHorizontal, "n1", "p2", "s2", 0.5); err != nil {
		t.Fatal(err)
	}
	if err := tree.Split("p2", terminal.SplitVertical, "n2", "p3", "s3", 0.5); err != nil {
		t.Fatal(err)
	}

	// Cycle next/prev in DFS order: p3 -> p1 -> p2 -> p3.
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

	// Spatial navigation:
	// From p3 (bottom-right): Up -> p2, Left -> p1.
	if got, err := tree.FocusDir(FocusUp); err != nil || got != "p2" {
		t.Fatalf("p3 FocusUp = (%q, %v), want p2", got, err)
	}
	// From p2 (top-right): Down -> p3.
	if got, err := tree.FocusDir(FocusDown); err != nil || got != "p3" {
		t.Fatalf("p2 FocusDown = (%q, %v), want p3", got, err)
	}
	// From p3: Left -> p1.
	if got, err := tree.FocusDir(FocusLeft); err != nil || got != "p1" {
		t.Fatalf("p3 FocusLeft = (%q, %v), want p1", got, err)
	}
	// From p1: Left (at edge) stays on p1.
	if got, err := tree.FocusDir(FocusLeft); err != nil || got != "p1" {
		t.Fatalf("p1 FocusLeft at edge = (%q, %v), want p1", got, err)
	}
	// From p1: Right -> p2 or p3 (adjacent on right, both 0.5 overlap, p2 is first/symmetric).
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

	// Full split tree JSON round-trip preserves structure and clamps ratios.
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
