package desktop

import (
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/domain"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	"github.com/Rycen7822/NeoWarp/desktop/review"
)

const (
	maxReviewToolFiles     = 128
	maxReviewToolTurnBytes = 2 * 1024 * 1024
)

type rawToolFileChange struct {
	path      string
	diff      string
	additions int
	deletions int
}

func currentTurnRowsStart(rows []*chatui.MessageRow) int {
	if len(rows) == 0 {
		return 0
	}
	for i := len(rows) - 1; i >= 0; i-- {
		r := rows[i]
		if r == nil {
			continue
		}
		if r.Role == chatui.RoleUser || r.NoticeKind == "cleared" {
			return i + 1
		}
	}
	return 0
}

func extractCurrentTurnToolChanges(sess *chatui.SessionState, baseRoot string) ([]domain.ToolChange, bool) {
	if sess == nil {
		return nil, false
	}
	rows := sess.Rows.Peek()
	startIdx := currentTurnRowsStart(rows)
	if startIdx >= len(rows) {
		return nil, false
	}

	const sep = "\n" + review.ToolOperationSeparator + "\n"
	order := make([]string, 0, 8)
	byPath := make(map[string]*domain.ToolChange, 8)
	totalBytes := 0
	limited := false

	for _, row := range rows[startIdx:] {
		if row == nil || row.Role == chatui.RoleUser {
			continue
		}
		for _, tb := range row.Tools.Peek() {
			if !toolBlockEligibleForReview(tb) {
				continue
			}
			parts := splitToolDiffByFile(tb.Path, tb.DiffPatch, tb.Additions, tb.Deletions)
			for _, part := range parts {
				normPath := normalizeToolReviewPath(part.path, baseRoot)
				if normPath == "" {
					continue
				}
				diffBody, capped := adapters.CapDiffBytes(part.diff, domain.MaxDiffBytes)
				add, rem := part.additions, part.deletions
				if add == 0 && rem == 0 && diffBody != "" {
					add, rem = adapters.CountPatchDiffLines(diffBody)
				}
				if diffBody == "" && add == 0 && rem == 0 {
					continue
				}
				truncated := capped || (diffBody == "" && (add > 0 || rem > 0))
				if existing, ok := byPath[normPath]; ok {
					if diffBody != "" {
						if existing.Diff == "" && !existing.Truncated {
							if totalBytes+len(diffBody) <= maxReviewToolTurnBytes {
								existing.Diff = diffBody
								totalBytes += len(diffBody)
							} else {
								existing.Truncated = true
								limited = true
							}
						} else if !existing.Truncated {
							appended := len(sep) + len(diffBody)
							if len(existing.Diff)+appended <= domain.MaxDiffBytes &&
								totalBytes+appended <= maxReviewToolTurnBytes {
								existing.Diff += sep + diffBody
								totalBytes += appended
							} else {
								existing.Truncated = true
								limited = true
							}
						}
					}
					existing.Additions += add
					existing.Deletions += rem
					if truncated {
						existing.Truncated = true
					}
					continue
				}
				if len(order) >= maxReviewToolFiles {
					limited = true
					continue
				}
				if diffBody != "" && totalBytes+len(diffBody) > maxReviewToolTurnBytes {
					diffBody = ""
					truncated = true
					limited = true
				}
				totalBytes += len(diffBody)
				ch := &domain.ToolChange{
					Path:      normPath,
					Diff:      diffBody,
					Additions: add,
					Deletions: rem,
					Truncated: truncated,
				}
				byPath[normPath] = ch
				order = append(order, normPath)
			}
		}
	}

	if len(order) == 0 {
		return nil, limited
	}
	out := make([]domain.ToolChange, 0, len(order))
	for _, p := range order {
		out = append(out, *byPath[p])
	}
	return out, limited
}

func countCurrentTurnToolChanges(sess *chatui.SessionState, baseRoot string) int {
	if sess == nil {
		return 0
	}
	rows := sess.Rows.Peek()
	startIdx := currentTurnRowsStart(rows)
	if startIdx >= len(rows) {
		return 0
	}
	var seen map[string]struct{}
	for _, row := range rows[startIdx:] {
		if row == nil || row.Role == chatui.RoleUser {
			continue
		}
		for _, tb := range row.Tools.Peek() {
			if !toolBlockEligibleForReview(tb) {
				continue
			}
			for _, part := range splitToolDiffByFile(tb.Path, tb.DiffPatch, tb.Additions, tb.Deletions) {
				normPath := normalizeToolReviewPath(part.path, baseRoot)
				if normPath == "" {
					continue
				}
				if seen == nil {
					seen = make(map[string]struct{}, 8)
				}
				seen[normPath] = struct{}{}
				if len(seen) >= maxReviewToolFiles {
					return maxReviewToolFiles
				}
			}
		}
	}
	return len(seen)
}

func toolBlockEligibleForReview(tb chatui.ToolBlock) bool {
	if tb.Status == chatui.ToolStatusFailed || tb.Status == chatui.ToolStatusInterrupted {
		return false
	}
	if tb.IsSubagent || tb.IsQuestion || tb.IsReceipt || tb.ActiveThinking || tb.IsBackgroundTask {
		return false
	}
	return tb.DiffPatch != "" || (tb.Path != "" && (tb.Additions > 0 || tb.Deletions > 0))
}

func splitToolDiffByFile(fallbackPath, diff string, fallbackAdd, fallbackRem int) []rawToolFileChange {
	trimmed := strings.TrimSpace(diff)
	if trimmed == "" {
		if strings.TrimSpace(fallbackPath) == "" || (fallbackAdd == 0 && fallbackRem == 0) {
			return nil
		}
		return []rawToolFileChange{{
			path:      fallbackPath,
			additions: fallbackAdd,
			deletions: fallbackRem,
		}}
	}
	if strings.Contains(trimmed, "*** Update File:") || strings.Contains(trimmed, "*** Add File:") ||
		strings.Contains(trimmed, "*** Delete File:") {
		if parts := splitCodexApplyPatch(diff); len(parts) > 0 {
			return parts
		}
	}
	if parts := splitUnifiedMultiFilePatch(diff); len(parts) > 1 {
		return parts
	}
	path := strings.TrimSpace(fallbackPath)
	if path == "" {
		if parts := splitUnifiedMultiFilePatch(diff); len(parts) == 1 && parts[0].path != "" {
			return parts
		}
	}
	add, rem := fallbackAdd, fallbackRem
	if add == 0 && rem == 0 {
		add, rem = adapters.CountPatchDiffLines(diff)
	}
	return []rawToolFileChange{{
		path:      path,
		diff:      diff,
		additions: add,
		deletions: rem,
	}}
}

func splitCodexApplyPatch(patch string) []rawToolFileChange {
	var parts []rawToolFileChange
	var curPath string
	var body strings.Builder

	flush := func() {
		if curPath == "" {
			return
		}
		d := body.String()
		add, rem := adapters.CountPatchDiffLines(d)
		if add > 0 || rem > 0 {
			parts = append(parts, rawToolFileChange{
				path:      curPath,
				diff:      d,
				additions: add,
				deletions: rem,
			})
		}
		curPath = ""
		body.Reset()
	}

	norm := strings.ReplaceAll(patch, "\r\n", "\n")
	for _, line := range strings.Split(norm, "\n") {
		if strings.HasPrefix(line, "*** ") {
			if moved, ok := strings.CutPrefix(line, "*** Move to: "); ok {
				curPath = strings.TrimSpace(moved)
				continue
			}
			flush()
			if p, ok := strings.CutPrefix(line, "*** Update File: "); ok {
				curPath = strings.TrimSpace(p)
			} else if p, ok := strings.CutPrefix(line, "*** Add File: "); ok {
				curPath = strings.TrimSpace(p)
			} else if p, ok := strings.CutPrefix(line, "*** Delete File: "); ok {
				curPath = strings.TrimSpace(p)
			}
			continue
		}
		if curPath != "" {
			body.WriteString(line)
			body.WriteByte('\n')
		}
	}
	flush()
	return parts
}

func splitUnifiedMultiFilePatch(patch string) []rawToolFileChange {
	norm := strings.ReplaceAll(patch, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	var parts []rawToolFileChange
	var curPath string
	var buf strings.Builder
	hasBody := false

	flush := func() {
		if !hasBody || curPath == "" {
			buf.Reset()
			curPath = ""
			hasBody = false
			return
		}
		d := buf.String()
		add, rem := adapters.CountPatchDiffLines(d)
		if add > 0 || rem > 0 {
			parts = append(parts, rawToolFileChange{
				path:      curPath,
				diff:      d,
				additions: add,
				deletions: rem,
			})
		}
		buf.Reset()
		curPath = ""
		hasBody = false
	}

	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if strings.HasPrefix(line, "diff --git ") {
			flush()
			if p := parseGitDiffHeaderPath(line); p != "" {
				curPath = p
			}
			buf.WriteString(line)
			buf.WriteByte('\n')
			continue
		}
		if strings.HasPrefix(line, "--- ") && i+1 < len(lines) && strings.HasPrefix(lines[i+1], "+++ ") {
			if hasBody {
				flush()
			}
			oldP := trimDiffHeaderPrefix(strings.TrimPrefix(line, "--- "))
			newP := trimDiffHeaderPrefix(strings.TrimPrefix(lines[i+1], "+++ "))
			if newP != "" && newP != "/dev/null" {
				curPath = newP
			} else if oldP != "" && oldP != "/dev/null" {
				curPath = oldP
			}
			buf.WriteString(line)
			buf.WriteByte('\n')
			buf.WriteString(lines[i+1])
			buf.WriteByte('\n')
			i++
			continue
		}
		if curPath != "" || buf.Len() > 0 {
			if strings.HasPrefix(line, "@@ ") || strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-") {
				hasBody = true
			}
			buf.WriteString(line)
			buf.WriteByte('\n')
		}
	}
	flush()
	return parts
}

func parseGitDiffHeaderPath(line string) string {
	rest := strings.TrimSpace(strings.TrimPrefix(line, "diff --git "))
	if idx := strings.LastIndex(rest, " b/"); idx >= 0 {
		return strings.TrimSpace(rest[idx+3:])
	}
	fields := strings.Fields(rest)
	if len(fields) >= 2 {
		return trimDiffHeaderPrefix(fields[len(fields)-1])
	}
	return ""
}

func trimDiffHeaderPrefix(raw string) string {
	s := strings.TrimSpace(raw)
	if tab := strings.IndexByte(s, '\t'); tab >= 0 {
		s = strings.TrimSpace(s[:tab])
	}
	s = strings.Trim(s, `"`)
	if strings.HasPrefix(s, "a/") || strings.HasPrefix(s, "b/") {
		return s[2:]
	}
	return s
}

func normalizeToolReviewPath(rawPath, baseRoot string) string {
	p := normalizeChatFilePath(rawPath)
	if p == "" {
		return ""
	}
	p = strings.TrimPrefix(p, `\\?\`)
	pSlash := strings.TrimPrefix(filepath.ToSlash(p), "./")
	root := strings.TrimSpace(baseRoot)
	if root == "" {
		return pSlash
	}
	root = strings.TrimPrefix(root, `\\?\`)
	rootSlash := strings.TrimRight(filepath.ToSlash(root), "/")
	if rootSlash == "" {
		return pSlash
	}
	if runtime.GOOS == "windows" {
		lowP := strings.ToLower(pSlash)
		lowR := strings.ToLower(rootSlash)
		if strings.HasPrefix(lowP, lowR+"/") {
			rel := strings.TrimLeft(pSlash[len(rootSlash)+1:], "/")
			if rel != "" {
				return rel
			}
		}
	} else if strings.HasPrefix(pSlash, rootSlash+"/") {
		rel := strings.TrimLeft(pSlash[len(rootSlash)+1:], "/")
		if rel != "" {
			return rel
		}
	}
	return pSlash
}

func (sh *Shell) activeChatSessionForReview() *chatui.SessionState {
	if sh == nil {
		return nil
	}
	if chatTabID := sh.ActiveChatTabID(); chatTabID != "" {
		return sh.ChatSessionForTab(chatTabID)
	}
	if sh.workspace != nil {
		paneID := sh.workspace.ActivePaneID()
		if paneID != "" && sh.workspace.HasPaneCover(paneID) {
			sh.mu.RLock()
			sess := sh.paneCovers[paneID]
			sh.mu.RUnlock()
			if sess != nil {
				return sess
			}
		}
	}
	if sh.mode != nil && sh.mode.Peek() == ModeSplit && sh.inspector != nil && sh.inspector.Peek() == PaneChat {
		return sh.SplitChatSession()
	}
	return nil
}

func (sh *Shell) activeChatWorkspaceRootForReview(sess *chatui.SessionState) string {
	if sh == nil {
		return ""
	}
	if sh.wb != nil && sh.wb.reviewState != nil {
		if root := strings.TrimSpace(sh.wb.reviewState.EffectiveRepoRoot()); root != "" {
			return root
		}
	}
	if sess == nil {
		sess = sh.activeChatSessionForReview()
	}
	if sess != nil {
		if dir := strings.TrimSpace(sh.chatSessionWorkspaceDir(sess)); dir != "" {
			return dir
		}
	}
	return ""
}

func (sh *Shell) syncReviewToolChanges(forceFull bool) {
	if sh == nil || sh.closed.Load() || sh.wb == nil || sh.wb.reviewState == nil {
		return
	}
	sh.syncReviewToolChangesForSession(sh.activeChatSessionForReview(), forceFull)
}

func (sh *Shell) syncReviewToolChangesForSession(sess *chatui.SessionState, forceFull bool) {
	if sh == nil || sh.closed.Load() || sh.wb == nil || sh.wb.reviewState == nil {
		return
	}
	revState := sh.wb.reviewState
	active := sh.activeChatSessionForReview()
	if active == nil {
		if !sh.wb.reviewToolSourceChat {
			return
		}
		sh.wb.reviewToolSourceChat = false
		revState.SetToolChanges(nil)
		revState.SetToolSessionInfo("", false)
		return
	}
	if sess != nil && sess != active {
		return
	}
	sh.wb.reviewToolSourceChat = true
	sess = active

	baseRoot := sh.activeChatWorkspaceRootForReview(sess)
	showFull := forceFull || (sh.isGitReviewVisible() && revState.ViewMode() == review.ViewToolClaimedEdits)
	if !showFull {
		revState.SetToolSummaryCount(countCurrentTurnToolChanges(sess, baseRoot))
		return
	}
	changes, limited := extractCurrentTurnToolChanges(sess, baseRoot)
	revState.SetToolChanges(changes)
	revState.SetToolSessionInfo("", limited)
}
