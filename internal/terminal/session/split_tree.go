package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/terminal"
)

const (
	// MinSplitRatio is the lower clamp bound for binary split ratios.
	MinSplitRatio float32 = 0.1
	// MaxSplitRatio is the upper clamp bound for binary split ratios.
	MaxSplitRatio float32 = 0.9
	// DefaultSplitRatio is the initial 50/50 split ratio.
	DefaultSplitRatio float32 = 0.5
)

var (
	// ErrPaneNotFound is returned when a referenced leaf pane ID does not exist.
	ErrPaneNotFound = errors.New("session: pane not found")
	// ErrSplitNodeNotFound is returned when a referenced internal split node ID does not exist.
	ErrSplitNodeNotFound = errors.New("session: split node not found")
	// ErrInvalidSplitDirection is returned for unrecognized SplitDirection values.
	ErrInvalidSplitDirection = errors.New("session: invalid split direction")
	// ErrEmptySplitTree is returned when operating on a split tree with no panes.
	ErrEmptySplitTree = errors.New("session: split tree is empty")
)

// FocusDirection selects how focus moves within a SplitTree.
type FocusDirection string

const (
	FocusNext  FocusDirection = "next"
	FocusPrev  FocusDirection = "prev"
	FocusLeft  FocusDirection = "left"
	FocusRight FocusDirection = "right"
	FocusUp    FocusDirection = "up"
	FocusDown  FocusDirection = "down"
)

// PaneRect describes a leaf pane's normalized [0..1] geometry within its tab.
type PaneRect struct {
	PaneID    string
	SessionID string
	X, Y      float32
	W, H      float32
}

// TabMetadata supplies metadata used to serialize a SplitTree into config.TabLayout.
type TabMetadata struct {
	Title     string
	Host      terminal.HostTarget
	WSLDistro string
	Shell     terminal.ShellKind
	CWD       string
}

// ClampRatio clamps a split ratio into [MinSplitRatio, MaxSplitRatio] (0.1..0.9).
// NaN falls back to DefaultSplitRatio (0.5).
func ClampRatio(ratio float32) float32 {
	if math.IsNaN(float64(ratio)) {
		return DefaultSplitRatio
	}
	if ratio < MinSplitRatio {
		return MinSplitRatio
	}
	if ratio > MaxSplitRatio {
		return MaxSplitRatio
	}
	return ratio
}

func validSplitDirection(dir terminal.SplitDirection) bool {
	return dir == terminal.SplitHorizontal || dir == terminal.SplitVertical
}

// SplitTree manages a tab's binary tree of split panes and active pane focus.
// SplitHorizontal arranges First on the left and Second on the right.
// SplitVertical arranges First on top and Second on the bottom.
type SplitTree struct {
	root         *terminal.PaneNode
	activePaneID string
}

// NewSplitTree constructs a single-pane SplitTree with rootPaneID active.
func NewSplitTree(rootPaneID, sessionID string) *SplitTree {
	if rootPaneID == "" {
		return &SplitTree{}
	}
	return &SplitTree{
		root: &terminal.PaneNode{
			ID:        rootPaneID,
			SessionID: sessionID,
		},
		activePaneID: rootPaneID,
	}
}

// SetLeafSessionID updates the SessionID stored on leaf paneID if present.
func (t *SplitTree) SetLeafSessionID(paneID, sessionID string) {
	if leaf := t.findLeafNode(t.root, paneID); leaf != nil {
		leaf.SessionID = sessionID
	}
}

// NewSplitTreeFromRoot reconstructs a SplitTree from a PaneNode hierarchy,
// clamping all internal split ratios into [0.1, 0.9] and ensuring ActivePaneID
// points to an existing leaf.
func NewSplitTreeFromRoot(root *terminal.PaneNode, activePaneID string) (*SplitTree, error) {
	if root == nil {
		return &SplitTree{}, nil
	}
	cloned, err := cloneAndNormalizeNode(root)
	if err != nil {
		return nil, err
	}
	t := &SplitTree{root: cloned}
	if activePaneID != "" && t.findLeafNode(t.root, activePaneID) != nil {
		t.activePaneID = activePaneID
	} else if first := firstLeaf(t.root); first != nil {
		t.activePaneID = first.ID
	}
	return t, nil
}

func cloneAndNormalizeNode(n *terminal.PaneNode) (*terminal.PaneNode, error) {
	if n == nil {
		return nil, nil
	}
	if n.ID == "" {
		return nil, errors.New("session: pane node missing ID")
	}
	if n.IsLeaf() {
		return &terminal.PaneNode{
			ID:        n.ID,
			SessionID: n.SessionID,
		}, nil
	}
	if n.First == nil || n.Second == nil {
		return nil, fmt.Errorf("session: split node %q must have both First and Second children", n.ID)
	}
	if !validSplitDirection(n.Direction) {
		return nil, fmt.Errorf("%w: %q", ErrInvalidSplitDirection, n.Direction)
	}
	first, err := cloneAndNormalizeNode(n.First)
	if err != nil {
		return nil, err
	}
	second, err := cloneAndNormalizeNode(n.Second)
	if err != nil {
		return nil, err
	}
	ratio := n.Ratio
	if ratio == 0 {
		ratio = DefaultSplitRatio
	}
	return &terminal.PaneNode{
		ID:        n.ID,
		Direction: n.Direction,
		Ratio:     ClampRatio(ratio),
		First:     first,
		Second:    second,
	}, nil
}

// Root returns a deep copy of the root PaneNode (or nil if empty).
func (t *SplitTree) Root() *terminal.PaneNode {
	return cloneNode(t.root)
}

// ActivePaneID returns the currently focused leaf pane ID.
func (t *SplitTree) ActivePaneID() string {
	return t.activePaneID
}

// IsEmpty reports whether the split tree contains zero panes.
func (t *SplitTree) IsEmpty() bool {
	return t.root == nil
}

// Split replaces targetPaneID with an internal split node holding the original
// pane as First and a new leaf pane as Second, then moves focus to newPaneID.
func (t *SplitTree) Split(
	targetPaneID string,
	dir terminal.SplitDirection,
	newSplitID, newPaneID, newSessionID string,
	ratio float32,
) error {
	if t.root == nil {
		return ErrEmptySplitTree
	}
	if !validSplitDirection(dir) {
		return fmt.Errorf("%w: %q", ErrInvalidSplitDirection, dir)
	}
	if newSplitID == "" || newPaneID == "" {
		return errors.New("session: split and pane IDs must be non-empty")
	}
	if ratio == 0 {
		ratio = DefaultSplitRatio
	}
	slot := t.findLeafSlot(&t.root, targetPaneID)
	if slot == nil {
		return fmt.Errorf("%w: %q", ErrPaneNotFound, targetPaneID)
	}
	existing := *slot
	newLeaf := &terminal.PaneNode{
		ID:        newPaneID,
		SessionID: newSessionID,
	}
	*slot = &terminal.PaneNode{
		ID:        newSplitID,
		Direction: dir,
		Ratio:     ClampRatio(ratio),
		First:     existing,
		Second:    newLeaf,
	}
	t.activePaneID = newPaneID
	return nil
}

// Close removes leaf paneID and promotes its sibling into the parent split
// node's position. If paneID is the sole root pane, the tree becomes empty and
// treeEmpty is true. Returns the closed pane's SessionID.
func (t *SplitTree) Close(paneID string) (closedSessionID string, promoted bool, treeEmpty bool, err error) {
	if t.root == nil {
		return "", false, true, ErrEmptySplitTree
	}
	if t.root.IsLeaf() {
		if t.root.ID != paneID {
			return "", false, false, fmt.Errorf("%w: %q", ErrPaneNotFound, paneID)
		}
		sid := t.root.SessionID
		t.root = nil
		t.activePaneID = ""
		return sid, false, true, nil
	}

	parentSlot, targetIsFirst := t.findParentSlot(&t.root, paneID)
	if parentSlot == nil {
		return "", false, false, fmt.Errorf("%w: %q", ErrPaneNotFound, paneID)
	}
	parent := *parentSlot
	var target, sibling *terminal.PaneNode
	if targetIsFirst {
		target = parent.First
		sibling = parent.Second
	} else {
		target = parent.Second
		sibling = parent.First
	}
	closedSessionID = target.SessionID
	*parentSlot = sibling
	if t.activePaneID == paneID {
		if next := firstLeaf(sibling); next != nil {
			t.activePaneID = next.ID
		} else {
			t.activePaneID = ""
		}
	}
	return closedSessionID, true, false, nil
}

// Resize updates internal split node nodeID's ratio, clamped to [0.1, 0.9].
func (t *SplitTree) Resize(nodeID string, ratio float32) error {
	if t.root == nil {
		return ErrEmptySplitTree
	}
	node := findSplitNode(t.root, nodeID)
	if node == nil {
		return fmt.Errorf("%w: %q", ErrSplitNodeNotFound, nodeID)
	}
	node.Ratio = ClampRatio(ratio)
	return nil
}

// Focus sets active focus to leaf paneID.
func (t *SplitTree) Focus(paneID string) error {
	if t.root == nil {
		return ErrEmptySplitTree
	}
	if t.findLeafNode(t.root, paneID) == nil {
		return fmt.Errorf("%w: %q", ErrPaneNotFound, paneID)
	}
	t.activePaneID = paneID
	return nil
}

// FocusDir moves active focus according to dir (next/prev cycle in DFS order;
// left/right/up/down pick the best geometric neighbor). If no neighbor exists
// in a spatial direction, focus remains unchanged and the current pane ID is returned.
func (t *SplitTree) FocusDir(dir FocusDirection) (string, error) {
	if t.root == nil {
		return "", ErrEmptySplitTree
	}
	if t.activePaneID == "" || t.findLeafNode(t.root, t.activePaneID) == nil {
		if first := firstLeaf(t.root); first != nil {
			t.activePaneID = first.ID
		}
	}
	nextID, ok := t.Neighbor(t.activePaneID, dir)
	if ok {
		t.activePaneID = nextID
	}
	return t.activePaneID, nil
}

// Neighbor resolves the target leaf pane ID from paneID in direction dir.
func (t *SplitTree) Neighbor(paneID string, dir FocusDirection) (string, bool) {
	if t.root == nil {
		return "", false
	}
	switch dir {
	case FocusNext, FocusPrev:
		leaves := t.Leaves()
		if len(leaves) <= 1 {
			return paneID, false
		}
		idx := -1
		for i, leaf := range leaves {
			if leaf.ID == paneID {
				idx = i
				break
			}
		}
		if idx < 0 {
			return leaves[0].ID, true
		}
		if dir == FocusNext {
			return leaves[(idx+1)%len(leaves)].ID, true
		}
		return leaves[(idx-1+len(leaves))%len(leaves)].ID, true
	case FocusLeft, FocusRight, FocusUp, FocusDown:
		return t.spatialNeighbor(paneID, dir)
	default:
		return paneID, false
	}
}

// LayoutRects returns normalized [0..1] rectangles for all leaf panes in DFS order.
func (t *SplitTree) LayoutRects() []PaneRect {
	if t.root == nil {
		return nil
	}
	var out []PaneRect
	collectRects(t.root, 0, 0, 1, 1, &out)
	return out
}

func collectRects(n *terminal.PaneNode, x, y, w, h float32, out *[]PaneRect) {
	if n == nil {
		return
	}
	if n.IsLeaf() {
		*out = append(*out, PaneRect{
			PaneID:    n.ID,
			SessionID: n.SessionID,
			X:         x,
			Y:         y,
			W:         w,
			H:         h,
		})
		return
	}
	r := ClampRatio(n.Ratio)
	if n.Direction == terminal.SplitVertical {
		firstH := h * r
		collectRects(n.First, x, y, w, firstH, out)
		collectRects(n.Second, x, y+firstH, w, h-firstH, out)
		return
	}
	firstW := w * r
	collectRects(n.First, x, y, firstW, h, out)
	collectRects(n.Second, x+firstW, y, w-firstW, h, out)
}

func (t *SplitTree) spatialNeighbor(paneID string, dir FocusDirection) (string, bool) {
	rects := t.LayoutRects()
	var src PaneRect
	found := false
	for _, r := range rects {
		if r.PaneID == paneID {
			src = r
			found = true
			break
		}
	}
	if !found {
		return "", false
	}

	const eps = float32(1e-4)
	srcCX := src.X + src.W/2
	srcCY := src.Y + src.H/2

	bestID := ""
	bestGap := float32(math.MaxFloat32)
	bestOverlap := float32(-1)
	bestDist := float32(math.MaxFloat32)

	for _, cand := range rects {
		if cand.PaneID == src.PaneID {
			continue
		}
		var gap, overlap, crossDist float32
		switch dir {
		case FocusRight:
			if cand.X < src.X+src.W-eps {
				continue
			}
			gap = max(0, cand.X-(src.X+src.W))
			overlap = spanOverlap(src.Y, src.Y+src.H, cand.Y, cand.Y+cand.H)
			crossDist = abs32((cand.Y + cand.H/2) - srcCY)
		case FocusLeft:
			if cand.X+cand.W > src.X+eps {
				continue
			}
			gap = max(0, src.X-(cand.X+cand.W))
			overlap = spanOverlap(src.Y, src.Y+src.H, cand.Y, cand.Y+cand.H)
			crossDist = abs32((cand.Y + cand.H/2) - srcCY)
		case FocusDown:
			if cand.Y < src.Y+src.H-eps {
				continue
			}
			gap = max(0, cand.Y-(src.Y+src.H))
			overlap = spanOverlap(src.X, src.X+src.W, cand.X, cand.X+cand.W)
			crossDist = abs32((cand.X + cand.W/2) - srcCX)
		case FocusUp:
			if cand.Y+cand.H > src.Y+eps {
				continue
			}
			gap = max(0, src.Y-(cand.Y+cand.H))
			overlap = spanOverlap(src.X, src.X+src.W, cand.X, cand.X+cand.W)
			crossDist = abs32((cand.X + cand.W/2) - srcCX)
		}
		if overlap <= eps {
			continue
		}
		better := false
		switch {
		case bestID == "":
			better = true
		case gap < bestGap-eps:
			better = true
		case abs32(gap-bestGap) <= eps && overlap > bestOverlap+eps:
			better = true
		case abs32(gap-bestGap) <= eps && abs32(overlap-bestOverlap) <= eps && crossDist < bestDist:
			better = true
		}
		if better {
			bestID = cand.PaneID
			bestGap = gap
			bestOverlap = overlap
			bestDist = crossDist
		}
	}
	if bestID == "" {
		return paneID, false
	}
	return bestID, true
}

func spanOverlap(a0, a1, b0, b1 float32) float32 {
	lo := max(a0, b0)
	hi := min(a1, b1)
	if hi <= lo {
		return 0
	}
	return hi - lo
}

func abs32(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}

// Leaves returns deep copies of all leaf PaneNodes in depth-first left-to-right order.
func (t *SplitTree) Leaves() []*terminal.PaneNode {
	var out []*terminal.PaneNode
	collectLeaves(t.root, &out)
	return out
}

func collectLeaves(n *terminal.PaneNode, out *[]*terminal.PaneNode) {
	if n == nil {
		return
	}
	if n.IsLeaf() {
		*out = append(*out, cloneNode(n))
		return
	}
	collectLeaves(n.First, out)
	collectLeaves(n.Second, out)
}

// LeafCount returns the number of leaf panes in the tree.
func (t *SplitTree) LeafCount() int {
	return countLeaves(t.root)
}

func countLeaves(n *terminal.PaneNode) int {
	if n == nil {
		return 0
	}
	if n.IsLeaf() {
		return 1
	}
	return countLeaves(n.First) + countLeaves(n.Second)
}

// FindLeaf returns a deep copy of the leaf node with ID == paneID.
func (t *SplitTree) FindLeaf(paneID string) (*terminal.PaneNode, bool) {
	n := t.findLeafNode(t.root, paneID)
	if n == nil {
		return nil, false
	}
	return cloneNode(n), true
}

// FindSplit returns a deep copy of the internal split node with ID == nodeID.
func (t *SplitTree) FindSplit(nodeID string) (*terminal.PaneNode, bool) {
	n := findSplitNode(t.root, nodeID)
	if n == nil {
		return nil, false
	}
	return cloneNode(n), true
}

// FindBySession locates the leaf node carrying sessionID.
func (t *SplitTree) FindBySession(sessionID string) (*terminal.PaneNode, bool) {
	n := findLeafBySession(t.root, sessionID)
	if n == nil {
		return nil, false
	}
	return cloneNode(n), true
}

// ToTabLayout projects the active pane's metadata (or the first leaf's if no
// active pane exists) into config.TabLayout for versioned JSON layout persistence.
func (t *SplitTree) ToTabLayout(lookup func(paneID string) TabMetadata) config.TabLayout {
	if t.root == nil || lookup == nil {
		return config.TabLayout{}
	}
	paneID := t.activePaneID
	if paneID == "" || t.findLeafNode(t.root, paneID) == nil {
		if first := firstLeaf(t.root); first != nil {
			paneID = first.ID
		}
	}
	if paneID == "" {
		return config.TabLayout{}
	}
	meta := lookup(paneID)
	return config.TabLayout{
		Title:     meta.Title,
		Host:      string(meta.Host),
		WSLDistro: meta.WSLDistro,
		Shell:     string(meta.Shell),
		CWD:       meta.CWD,
	}
}

// SpecFromTabLayout converts a persisted config.TabLayout into a
// terminal.SessionLaunchSpec ready for dormant restoration.
func SpecFromTabLayout(layout config.TabLayout) terminal.SessionLaunchSpec {
	host := terminal.HostTarget(layout.Host)
	if !host.Valid() {
		if layout.WSLDistro != "" {
			host = terminal.HostWSL
		} else {
			host = terminal.HostLocal
		}
	}
	shell := terminal.ShellKind(layout.Shell)
	if !shell.Valid() {
		shell = terminal.ShellUnknown
	}
	return terminal.SessionLaunchSpec{
		Host:      host,
		WSLDistro: layout.WSLDistro,
		Shell:     shell,
		CWD:       layout.CWD,
	}
}

// FromTabLayout constructs a single-pane SplitTree and corresponding
// SessionLaunchSpec from a persisted config.TabLayout.
func FromTabLayout(layout config.TabLayout, paneID, sessionID string) (*SplitTree, terminal.SessionLaunchSpec) {
	spec := SpecFromTabLayout(layout)
	spec.SessionID = sessionID
	return NewSplitTree(paneID, sessionID), spec
}

type splitTreeSnapshotJSON struct {
	ActivePaneID string             `json:"active_pane_id,omitempty"`
	Root         *terminal.PaneNode `json:"root,omitempty"`
}

// MarshalJSON serializes the complete binary split tree and active pane ID.
func (t *SplitTree) MarshalJSON() ([]byte, error) {
	return json.Marshal(splitTreeSnapshotJSON{
		ActivePaneID: t.activePaneID,
		Root:         t.root,
	})
}

// UnmarshalJSON restores a binary split tree, validating structure and clamping ratios.
func (t *SplitTree) UnmarshalJSON(data []byte) error {
	var snap splitTreeSnapshotJSON
	if err := json.Unmarshal(data, &snap); err != nil {
		return err
	}
	rebuilt, err := NewSplitTreeFromRoot(snap.Root, snap.ActivePaneID)
	if err != nil {
		return err
	}
	*t = *rebuilt
	return nil
}

func (t *SplitTree) findLeafNode(n *terminal.PaneNode, paneID string) *terminal.PaneNode {
	if n == nil {
		return nil
	}
	if n.IsLeaf() {
		if n.ID == paneID {
			return n
		}
		return nil
	}
	if found := t.findLeafNode(n.First, paneID); found != nil {
		return found
	}
	return t.findLeafNode(n.Second, paneID)
}

func (t *SplitTree) findLeafSlot(slot **terminal.PaneNode, paneID string) **terminal.PaneNode {
	if slot == nil || *slot == nil {
		return nil
	}
	n := *slot
	if n.IsLeaf() {
		if n.ID == paneID {
			return slot
		}
		return nil
	}
	if found := t.findLeafSlot(&n.First, paneID); found != nil {
		return found
	}
	return t.findLeafSlot(&n.Second, paneID)
}

func (t *SplitTree) findParentSlot(slot **terminal.PaneNode, paneID string) (**terminal.PaneNode, bool) {
	if slot == nil || *slot == nil || (*slot).IsLeaf() {
		return nil, false
	}
	n := *slot
	if n.First != nil && n.First.IsLeaf() && n.First.ID == paneID {
		return slot, true
	}
	if n.Second != nil && n.Second.IsLeaf() && n.Second.ID == paneID {
		return slot, false
	}
	if found, isFirst := t.findParentSlot(&n.First, paneID); found != nil {
		return found, isFirst
	}
	return t.findParentSlot(&n.Second, paneID)
}

func findSplitNode(n *terminal.PaneNode, nodeID string) *terminal.PaneNode {
	if n == nil || n.IsLeaf() {
		return nil
	}
	if n.ID == nodeID {
		return n
	}
	if found := findSplitNode(n.First, nodeID); found != nil {
		return found
	}
	return findSplitNode(n.Second, nodeID)
}

func findLeafBySession(n *terminal.PaneNode, sessionID string) *terminal.PaneNode {
	if n == nil || sessionID == "" {
		return nil
	}
	if n.IsLeaf() {
		if n.SessionID == sessionID {
			return n
		}
		return nil
	}
	if found := findLeafBySession(n.First, sessionID); found != nil {
		return found
	}
	return findLeafBySession(n.Second, sessionID)
}

func firstLeaf(n *terminal.PaneNode) *terminal.PaneNode {
	if n == nil {
		return nil
	}
	if n.IsLeaf() {
		return n
	}
	return firstLeaf(n.First)
}

func cloneNode(n *terminal.PaneNode) *terminal.PaneNode {
	if n == nil {
		return nil
	}
	cp := *n
	cp.First = cloneNode(n.First)
	cp.Second = cloneNode(n.Second)
	return &cp
}
