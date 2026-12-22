package livestream

import (
	"slices"
	"strings"
)

// TerminalTailer diffs consecutive terminal pane snapshots without duplicating
// earlier scrollback lines and detects completion once output settles.
type TerminalTailer struct {
	prevLines []string
	seenAny   bool
}

// TerminalDelta summarizes incremental output extracted from one terminal snapshot.
type TerminalDelta struct {
	Frames    []string
	TailLines []string
	NewBytes  int
	Status    string
}

// NewTerminalTailer returns an initialized TerminalTailer.
func NewTerminalTailer() *TerminalTailer {
	return &TerminalTailer{}
}

// Reset clears previously observed snapshot state.
func (t *TerminalTailer) Reset() {
	t.prevLines = nil
	t.seenAny = false
}

// IngestSnapshot diffs text against the previous snapshot and returns only new
// frames and tail lines, setting Status to "finished" when !running and no new lines arrive.
func (t *TerminalTailer) IngestSnapshot(text string, running bool) TerminalDelta {
	cur := normalizeSnapshotLines(text)
	var added []string
	if !t.seenAny {
		added = cur
		t.seenAny = true
	} else {
		added = diffSnapshotLines(t.prevLines, cur)
	}
	t.prevLines = cur

	var frames, tailLines []string
	newBytes := 0
	for _, rawLine := range added {
		newBytes += len(rawLine) + 1
		f, tl := SplitProgressFrames(rawLine)
		frames = append(frames, f...)
		tailLines = append(tailLines, tl...)
	}

	status := "live"
	if len(frames) == 0 && len(tailLines) == 0 {
		if !running {
			status = "finished"
		}
	}
	return TerminalDelta{
		Frames:    frames,
		TailLines: tailLines,
		NewBytes:  newBytes,
		Status:    status,
	}
}

func normalizeSnapshotLines(text string) []string {
	if text == "" {
		return nil
	}
	raw := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	lines := make([]string, 0, len(raw))
	for _, line := range raw {
		lines = append(lines, strings.TrimRight(StripANSI(line), " \t\r"))
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func diffSnapshotLines(prev, cur []string) []string {
	if len(cur) == 0 {
		return nil
	}
	if len(prev) == 0 {
		return cur
	}
	if slices.Equal(prev, cur) {
		return nil
	}
	if len(cur) < len(prev) && slices.Equal(prev[:len(cur)], cur) {
		return nil
	}
	kFull := longestSuffixPrefixOverlap(prev, cur)
	kStable := 0
	if len(prev) >= 2 {
		kStable = longestSuffixPrefixOverlap(prev[:len(prev)-1], cur)
	}
	if kFull >= kStable && kFull > 0 {
		return cur[kFull:]
	}
	if kStable > 0 {
		return cur[kStable:]
	}
	return cur
}

func longestSuffixPrefixOverlap(a, b []string) int {
	m := len(b)
	n := len(a)
	if m == 0 || n == 0 {
		return 0
	}
	pi := make([]int, m)
	for i := 1; i < m; i++ {
		j := pi[i-1]
		for j > 0 && b[i] != b[j] {
			j = pi[j-1]
		}
		if b[i] == b[j] {
			j++
		}
		pi[i] = j
	}
	start := 0
	if n > m {
		start = n - m
	}
	j := 0
	for i := start; i < n; i++ {
		for j > 0 && a[i] != b[j] {
			j = pi[j-1]
		}
		if a[i] == b[j] {
			j++
		}
		if j == m && i < n-1 {
			j = pi[j-1]
		}
	}
	return j
}
