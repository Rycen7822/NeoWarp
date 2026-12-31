package adapters

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
)

const (
	toolDiffContextLines  = 3
	toolDiffMaxHunkLines  = 512
	toolDiffMaxTotalLines = 1024
	toolDiffMaxMyersDist  = 512
	toolDiffMaxBytes      = 64 * 1024
)

func ExtractToolInputDiff(
	toolName, fallbackPath string,
	rawInput json.RawMessage,
) (filePath, patch string, added, removed int) {
	trimmed := bytes.TrimSpace(rawInput)
	if len(trimmed) < 2 || trimmed[0] != '{' {
		return strings.TrimSpace(fallbackPath), "", 0, 0
	}
	if !toolInputLikelyHasDiff(toolName, trimmed) {
		return strings.TrimSpace(fallbackPath), "", 0, 0
	}
	var m map[string]any
	if json.Unmarshal(trimmed, &m) != nil || m == nil {
		return strings.TrimSpace(fallbackPath), "", 0, 0
	}
	return ExtractToolInputDiffMap(toolName, fallbackPath, m)
}

// ExtractToolInputFilePath reads the first non-empty string field matching keys from a JSON object.
func ExtractToolInputFilePath(raw json.RawMessage, keys ...string) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '{' {
		return ""
	}
	var m map[string]any
	if json.Unmarshal(trimmed, &m) != nil || m == nil {
		return ""
	}
	if len(keys) == 0 {
		keys = []string{"file_path", "path", "filepath", "file", "notebook_path"}
	}
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func toolInputLikelyHasDiff(toolName string, raw []byte) bool {
	if isEditOrWriteToolName(toolName) {
		return true
	}
	return bytes.Contains(raw, []byte(`"old_string"`)) ||
		bytes.Contains(raw, []byte(`"oldText"`)) ||
		bytes.Contains(raw, []byte(`"old_text"`)) ||
		bytes.Contains(raw, []byte(`"Target"`)) ||
		bytes.Contains(raw, []byte(`"TargetContent"`)) ||
		bytes.Contains(raw, []byte(`"ReplacementChunks"`)) ||
		bytes.Contains(raw, []byte(`"patch"`)) ||
		bytes.Contains(raw, []byte(`"diff"`))
}

func ExtractToolInputDiffMap(
	toolName, fallbackPath string,
	m map[string]any,
) (filePath, patch string, added, removed int) {
	if m == nil {
		return normalizeToolDiffPath(fallbackPath), "", 0, 0
	}
	filePath = normalizeToolDiffPath(firstToolDiffString(
		m, "file_path", "path", "filepath", "file",
		"Path", "AbsolutePath", "TargetFile", "target_file", "notebook_path",
	))
	if filePath == "" {
		filePath = normalizeToolDiffPath(fallbackPath)
	}

	if existing := firstToolDiffNonBlankRaw(m, "diff_patch", "diff", "patch", "Patch", "input"); existing != "" {
		if looksLikePatchText(existing) {
			capped, _ := CapDiffBytes(existing, toolDiffMaxBytes)
			add, rem := CountPatchDiffLines(capped)
			return filePath, capped, add, rem
		}
	}

	if oldStr, newStr, ok := extractEditStringPair(m); ok {
		p, add, rem := BuildUnifiedDiff(filePath, oldStr, newStr, oldStr == "" && newStr != "")
		capped, _ := CapDiffBytes(p, toolDiffMaxBytes)
		return filePath, capped, add, rem
	}

	if rawEdits := firstToolDiffSlice(m, "edits", "Edits", "ReplacementChunks", "replacement_chunks"); len(rawEdits) > 0 {
		var hunks []string
		for _, item := range rawEdits {
			em, ok := item.(map[string]any)
			if !ok {
				continue
			}
			oldStr, newStr, okPair := extractEditStringPair(em)
			if !okPair {
				continue
			}
			hunk, add, rem := buildToolDiffHunk(oldStr, newStr)
			if hunk != "" {
				hunks = append(hunks, hunk)
				added += add
				removed += rem
			}
		}
		if len(hunks) > 0 {
			hdrPath := cleanToolDiffHeaderPath(filePath)
			patch = fmt.Sprintf("--- a/%s\n+++ b/%s\n%s", hdrPath, hdrPath, strings.Join(hunks, "\n"))
			capped, _ := CapDiffBytes(patch, toolDiffMaxBytes)
			return filePath, capped, added, removed
		}
	}

	if isWriteToolName(toolName) {
		if content, ok := firstToolDiffRawString(m, "content", "Content", "CodeContent", "new_source", "text"); ok && content != "" {
			p, add, rem := BuildUnifiedDiff(filePath, "", content, true)
			capped, _ := CapDiffBytes(p, toolDiffMaxBytes)
			return filePath, capped, add, rem
		}
	}
	return filePath, "", 0, 0
}

func ExtractToolOutputDiff(
	fallbackPath string,
	rawOutput json.RawMessage,
) (filePath, patch string, added, removed int) {
	trimmed := bytes.TrimSpace(rawOutput)
	if len(trimmed) < 2 || trimmed[0] != '{' {
		return normalizeToolDiffPath(fallbackPath), "", 0, 0
	}
	if !bytes.Contains(trimmed, []byte("structuredPatch")) &&
		!bytes.Contains(trimmed, []byte("metisWriteDiff")) &&
		!bytes.Contains(trimmed, []byte(`"diff"`)) &&
		!bytes.Contains(trimmed, []byte(`"diff_patch"`)) &&
		!bytes.Contains(trimmed, []byte(`"patch"`)) {
		return normalizeToolDiffPath(fallbackPath), "", 0, 0
	}
	var m map[string]any
	if json.Unmarshal(trimmed, &m) != nil || m == nil {
		return normalizeToolDiffPath(fallbackPath), "", 0, 0
	}
	return ExtractToolOutputDiffMap(fallbackPath, m)
}

func ExtractToolOutputDiffMap(
	fallbackPath string,
	m map[string]any,
) (filePath, patch string, added, removed int) {
	if m == nil {
		return normalizeToolDiffPath(fallbackPath), "", 0, 0
	}
	filePath = normalizeToolDiffPath(firstToolDiffString(m, "filePath", "file_path", "path", "Path"))
	if filePath == "" {
		filePath = normalizeToolDiffPath(fallbackPath)
	}
	if sp, ok := formatStructuredPatchHunks(m["structuredPatch"]); ok {
		capped, _ := CapDiffBytes(sp, toolDiffMaxBytes)
		add, rem := CountPatchDiffLines(capped)
		return filePath, capped, add, rem
	}
	if details, ok := m["details"].(map[string]any); ok && details != nil {
		if fp := normalizeToolDiffPath(firstToolDiffString(details, "filePath", "file_path", "path")); fp != "" && filePath == "" {
			filePath = fp
		}
		if wd, ok := details["metisWriteDiff"].(map[string]any); ok && wd != nil {
			if v, ok := wd["added"].(float64); ok && v >= 0 {
				added = int(v)
			}
			if v, ok := wd["removed"].(float64); ok && v >= 0 {
				removed = int(v)
			}
			if diffStr, ok := formatMetisWriteDiffRows(wd); ok {
				capped, _ := CapDiffBytes(diffStr, toolDiffMaxBytes)
				if added == 0 && removed == 0 {
					added, removed = CountPatchDiffLines(capped)
				}
				return filePath, capped, added, removed
			}
		}
		if sp, ok := formatStructuredPatchHunks(details["structuredPatch"]); ok {
			capped, _ := CapDiffBytes(sp, toolDiffMaxBytes)
			add, rem := CountPatchDiffLines(capped)
			return filePath, capped, add, rem
		}
		if d := firstToolDiffNonBlankRaw(details, "diff_patch", "diff", "patch"); d != "" {
			if _, hasFirst := details["firstChangedLine"]; hasFirst {
				d = StripPiDiffLineNumbers(d)
			}
			capped, _ := CapDiffBytes(d, toolDiffMaxBytes)
			if added == 0 && removed == 0 {
				added, removed = CountPatchDiffLines(capped)
			}
			return filePath, capped, added, removed
		}
	}
	if d := firstToolDiffNonBlankRaw(m, "diff_patch", "diff", "patch"); d != "" {
		if _, hasFirst := m["firstChangedLine"]; hasFirst {
			d = StripPiDiffLineNumbers(d)
		}
		capped, _ := CapDiffBytes(d, toolDiffMaxBytes)
		add, rem := CountPatchDiffLines(capped)
		return filePath, capped, add, rem
	}
	return filePath, "", added, removed
}

func CapDiffBytes(patch string, maxBytes int) (string, bool) {
	if maxBytes <= 0 || len(patch) <= maxBytes {
		return patch, false
	}
	cut := strings.LastIndexByte(patch[:maxBytes], '\n')
	if cut >= 0 {
		return patch[:cut+1], true
	}
	return "", true
}

func CountPatchDiffLines(patch string) (added, removed int) {
	for _, line := range strings.Split(strings.ReplaceAll(patch, "\r\n", "\n"), "\n") {
		if line == "" || strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---") ||
			strings.HasPrefix(line, "@@") || strings.HasPrefix(line, "*** ") {
			continue
		}
		switch line[0] {
		case '+':
			added++
		case '-':
			removed++
		}
	}
	return added, removed
}

func StripPiDiffLineNumbers(diff string) string {
	var b strings.Builder
	b.Grow(len(diff))
	norm := strings.TrimSuffix(strings.ReplaceAll(diff, "\r\n", "\n"), "\n")
	for _, line := range strings.Split(norm, "\n") {
		if len(line) == 0 || (line[0] != ' ' && line[0] != '+' && line[0] != '-') {
			b.WriteString(line)
			b.WriteByte('\n')
			continue
		}
		marker := line[0]
		rest := strings.TrimLeft(line[1:], " ")
		digits := 0
		for digits < len(rest) && rest[digits] >= '0' && rest[digits] <= '9' {
			digits++
		}
		if digits > 0 && digits < len(rest) && rest[digits] == ' ' {
			b.WriteByte(marker)
			b.WriteString(rest[digits+1:])
		} else if marker == ' ' && rest == "..." {
			b.WriteString("@@")
		} else {
			b.WriteString(line)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func BuildUnifiedDiff(filePath, oldText, newText string, isNewFile bool) (patch string, added, removed int) {
	hunk, add, rem := buildToolDiffHunk(oldText, newText)
	if hunk == "" {
		return "", 0, 0
	}
	hdrPath := cleanToolDiffHeaderPath(filePath)
	oldHdr := "a/" + hdrPath
	if isNewFile || oldText == "" {
		oldHdr = "/dev/null"
	}
	newHdr := "b/" + hdrPath
	if newText == "" {
		newHdr = "/dev/null"
	}
	return fmt.Sprintf("--- %s\n+++ %s\n%s", oldHdr, newHdr, hunk), add, rem
}

func baseToolName(name string) string {
	low := strings.ToLower(strings.TrimSpace(name))
	if idx := strings.LastIndexAny(low, ":./"); idx >= 0 && idx+1 < len(low) {
		low = low[idx+1:]
	}
	return low
}

func isWriteToolName(name string) bool {
	switch baseToolName(name) {
	case "write_file", "write", "create_file", "write_to_file", "notebook_edit", "notebookedit":
		return true
	default:
		return false
	}
}

func isEditOrWriteToolName(name string) bool {
	if isWriteToolName(name) {
		return true
	}
	base := baseToolName(name)
	return strings.Contains(base, "edit") ||
		strings.Contains(base, "write") ||
		strings.Contains(base, "patch") ||
		strings.Contains(base, "replace") ||
		strings.Contains(base, "create")
}

func looksLikePatchText(s string) bool {
	return strings.Contains(s, "@@ ") ||
		strings.Contains(s, "*** Begin Patch") ||
		strings.Contains(s, "*** Update File:") ||
		strings.Contains(s, "*** Add File:") ||
		strings.Contains(s, "diff --git ") ||
		(strings.Contains(s, "\n--- ") && strings.Contains(s, "\n+++ ")) ||
		(strings.HasPrefix(s, "--- ") && strings.Contains(s, "\n+++ "))
}

func extractEditStringPair(m map[string]any) (oldText, newText string, ok bool) {
	pairs := [][2]string{
		{"old_string", "new_string"},
		{"oldText", "newText"},
		{"old_text", "new_text"},
		{"Target", "Replacement"},
		{"target", "replacement"},
		{"TargetContent", "ReplacementContent"},
		{"target_content", "replacement_content"},
	}
	for _, pair := range pairs {
		o, hasO := m[pair[0]].(string)
		n, hasN := m[pair[1]].(string)
		if hasO || hasN {
			return o, n, true
		}
	}
	return "", "", false
}

func formatStructuredPatchHunks(raw any) (string, bool) {
	hunks, ok := raw.([]any)
	if !ok || len(hunks) == 0 {
		return "", false
	}
	var b strings.Builder
	for _, rawHunk := range hunks {
		hm, ok := rawHunk.(map[string]any)
		if !ok || hm == nil {
			return "", false
		}
		lines, ok := hm["lines"].([]any)
		if !ok || len(lines) == 0 {
			return "", false
		}
		fmt.Fprintf(
			&b, "@@ -%d,%d +%d,%d @@\n",
			toolDiffJSONInt(hm["oldStart"]),
			toolDiffJSONInt(hm["oldLines"]),
			toolDiffJSONInt(hm["newStart"]),
			toolDiffJSONInt(hm["newLines"]),
		)
		for _, rl := range lines {
			line, ok := rl.(string)
			if !ok {
				return "", false
			}
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	return b.String(), b.Len() > 0
}

func formatMetisWriteDiffRows(writeDiff map[string]any) (string, bool) {
	kind, _ := writeDiff["kind"].(string)
	if kind != "add" && kind != "update" {
		return "", false
	}
	rows, ok := writeDiff["rows"].([]any)
	if !ok || len(rows) == 0 {
		return "", false
	}
	var b strings.Builder
	for _, rawRow := range rows {
		rm, ok := rawRow.(map[string]any)
		if !ok || rm == nil {
			return "", false
		}
		rowKind, _ := rm["kind"].(string)
		var marker byte
		switch rowKind {
		case "add":
			marker = '+'
		case "remove":
			marker = '-'
		case "context":
			marker = ' '
		case "separator":
			b.WriteString("@@\n")
			continue
		default:
			continue
		}
		content, ok := rm["content"].(string)
		if !ok {
			return "", false
		}
		b.WriteByte(marker)
		b.WriteString(content)
		b.WriteByte('\n')
	}
	return b.String(), b.Len() > 0
}

func normalizeToolDiffPath(raw string) string {
	p := strings.TrimSpace(raw)
	if strings.HasPrefix(strings.ToLower(p), "file://") {
		p = p[7:]
		if len(p) >= 3 && p[0] == '/' && p[2] == ':' {
			p = p[1:]
		}
	}
	return p
}

func cleanToolDiffHeaderPath(filePath string) string {
	p := filepath.ToSlash(normalizeToolDiffPath(filePath))
	if p == "" {
		return "file"
	}
	return p
}

func firstToolDiffString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func firstToolDiffRawString(m map[string]any, keys ...string) (string, bool) {
	for _, k := range keys {
		if s, ok := m[k].(string); ok {
			return s, true
		}
	}
	return "", false
}

func firstToolDiffNonBlankRaw(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

func firstToolDiffSlice(m map[string]any, keys ...string) []any {
	for _, k := range keys {
		if sl, ok := m[k].([]any); ok && len(sl) > 0 {
			return sl
		}
	}
	return nil
}

func toolDiffJSONInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	default:
		return 0
	}
}

func splitToolDiffLines(s string) []string {
	if s == "" {
		return nil
	}
	norm := strings.ReplaceAll(s, "\r\n", "\n")
	norm = strings.TrimSuffix(norm, "\n")
	return strings.Split(norm, "\n")
}

type toolDiffOp struct {
	kind   byte
	oldIdx int
	newIdx int
}

func buildToolDiffHunk(oldText, newText string) (hunk string, added, removed int) {
	oldLines := splitToolDiffLines(oldText)
	newLines := splitToolDiffLines(newText)
	prefix := 0
	for prefix < len(oldLines) && prefix < len(newLines) && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	if prefix == len(oldLines) && prefix == len(newLines) {
		return "", 0, 0
	}
	suffix := 0
	for suffix < len(oldLines)-prefix && suffix < len(newLines)-prefix &&
		oldLines[len(oldLines)-1-suffix] == newLines[len(newLines)-1-suffix] {
		suffix++
	}
	oldMid := oldLines[prefix : len(oldLines)-suffix]
	newMid := newLines[prefix : len(newLines)-suffix]
	if ops, ok := diffToolLinesMyers(oldMid, newMid, toolDiffMaxMyersDist); ok {
		return formatToolUnifiedHunks(oldLines, newLines, prefix, suffix, ops)
	}
	return formatToolFallbackHunk(oldLines, newLines, prefix, suffix)
}

func formatToolUnifiedHunks(oldLines, newLines []string, prefix, suffix int, midOps []toolDiffOp) (string, int, int) {
	ctxBefore := min(prefix, toolDiffContextLines)
	ctxAfter := min(suffix, toolDiffContextLines)
	fullOps := make([]toolDiffOp, 0, ctxBefore+len(midOps)+ctxAfter)
	for i := prefix - ctxBefore; i < prefix; i++ {
		fullOps = append(fullOps, toolDiffOp{kind: ' ', oldIdx: i, newIdx: i})
	}
	for _, op := range midOps {
		fullOps = append(fullOps, toolDiffOp{
			kind:   op.kind,
			oldIdx: prefix + op.oldIdx,
			newIdx: prefix + op.newIdx,
		})
	}
	oldAfter := len(oldLines) - suffix
	newAfter := len(newLines) - suffix
	for i := 0; i < ctxAfter; i++ {
		fullOps = append(fullOps, toolDiffOp{kind: ' ', oldIdx: oldAfter + i, newIdx: newAfter + i})
	}

	added, removed := 0, 0
	for _, op := range midOps {
		switch op.kind {
		case '+':
			added++
		case '-':
			removed++
		}
	}

	type opRange struct{ start, end int }
	var changes []opRange
	for i := 0; i < len(fullOps); {
		if fullOps[i].kind == ' ' {
			i++
			continue
		}
		j := i + 1
		for j < len(fullOps) && fullOps[j].kind != ' ' {
			j++
		}
		changes = append(changes, opRange{start: i, end: j})
		i = j
	}
	if len(changes) == 0 {
		return "", 0, 0
	}

	var groups []opRange
	curStart := max(0, changes[0].start-toolDiffContextLines)
	curEnd := min(len(fullOps), changes[0].end+toolDiffContextLines)
	for _, ch := range changes[1:] {
		nextStart := max(0, ch.start-toolDiffContextLines)
		nextEnd := min(len(fullOps), ch.end+toolDiffContextLines)
		if nextStart <= curEnd {
			curEnd = nextEnd
		} else {
			groups = append(groups, opRange{start: curStart, end: curEnd})
			curStart, curEnd = nextStart, nextEnd
		}
	}
	groups = append(groups, opRange{start: curStart, end: curEnd})

	var hunks []string
	totalLines := 0
	for _, g := range groups {
		slice := fullOps[g.start:g.end]
		if len(slice) > toolDiffMaxHunkLines {
			slice = slice[:toolDiffMaxHunkLines]
		}
		if totalLines > 0 && totalLines+len(slice) > toolDiffMaxTotalLines {
			break
		}
		body := make([]string, 0, len(slice))
		oldCount, newCount := 0, 0
		firstOld, firstNew := -1, -1
		for _, op := range slice {
			switch op.kind {
			case '+':
				if firstNew < 0 {
					firstNew = op.newIdx
				}
				if firstOld < 0 {
					firstOld = op.oldIdx
				}
				newCount++
				body = append(body, "+"+newLines[op.newIdx])
			case '-':
				if firstOld < 0 {
					firstOld = op.oldIdx
				}
				if firstNew < 0 {
					firstNew = op.newIdx
				}
				oldCount++
				body = append(body, "-"+oldLines[op.oldIdx])
			default:
				if firstOld < 0 {
					firstOld = op.oldIdx
				}
				if firstNew < 0 {
					firstNew = op.newIdx
				}
				oldCount++
				newCount++
				body = append(body, " "+oldLines[op.oldIdx])
			}
		}
		oldStart := firstOld + 1
		if oldCount == 0 {
			oldStart = firstOld
			if len(oldLines) == 0 {
				oldStart = 0
			}
		}
		newStart := firstNew + 1
		if newCount == 0 {
			newStart = firstNew
			if len(newLines) == 0 {
				newStart = 0
			}
		}
		header := fmt.Sprintf("@@ -%d,%d +%d,%d @@", oldStart, oldCount, newStart, newCount)
		hunks = append(hunks, header+"\n"+strings.Join(body, "\n"))
		totalLines += len(body)
	}
	return strings.Join(hunks, "\n"), added, removed
}

func formatToolFallbackHunk(oldLines, newLines []string, prefix, suffix int) (string, int, int) {
	ctxBefore := min(prefix, toolDiffContextLines)
	ctxAfter := min(suffix, toolDiffContextLines)
	oldStartIdx := prefix - ctxBefore
	oldMid := oldLines[prefix : len(oldLines)-suffix]
	newMid := newLines[prefix : len(newLines)-suffix]
	added, removed := len(newMid), len(oldMid)

	budget := toolDiffMaxHunkLines - ctxBefore - ctxAfter
	oldCap, newCap := len(oldMid), len(newMid)
	if oldCap+newCap > budget && budget > 0 {
		half := budget / 2
		if oldCap > half && newCap > budget-half {
			oldCap = half
			newCap = budget - half
		} else if oldCap > half {
			oldCap = max(0, budget-newCap)
		} else {
			newCap = max(0, budget-oldCap)
		}
	}

	body := make([]string, 0, ctxBefore+oldCap+newCap+ctxAfter)
	for i := oldStartIdx; i < prefix; i++ {
		body = append(body, " "+oldLines[i])
	}
	for i := 0; i < oldCap; i++ {
		body = append(body, "-"+oldMid[i])
	}
	for i := 0; i < newCap; i++ {
		body = append(body, "+"+newMid[i])
	}
	afterStart := len(oldLines) - suffix
	for i := 0; i < ctxAfter; i++ {
		body = append(body, " "+oldLines[afterStart+i])
	}
	oldCount := ctxBefore + oldCap + ctxAfter
	newCount := ctxBefore + newCap + ctxAfter
	oldStart := oldStartIdx + 1
	if oldCount == 0 {
		oldStart = 0
	}
	newStart := oldStartIdx + 1
	if newCount == 0 {
		newStart = 0
	}
	header := fmt.Sprintf("@@ -%d,%d +%d,%d @@", oldStart, oldCount, newStart, newCount)
	return header + "\n" + strings.Join(body, "\n"), added, removed
}

func diffToolLinesMyers(a, b []string, maxD int) ([]toolDiffOp, bool) {
	n, m := len(a), len(b)
	limit := min(n+m, maxD)
	traceBuf := make([]int, 0, min((limit+1)*(limit+1), 4096))
	traceOff := make([]int, 0, min(limit+1, 64))
	foundD := -1

	for d := 0; d <= limit; d++ {
		width := 2*d + 1
		off := len(traceBuf)
		traceOff = append(traceOff, off)
		traceBuf = append(traceBuf, make([]int, width)...)
		cur := traceBuf[off : off+width]
		var prev []int
		if d > 0 {
			prevOff := traceOff[d-1]
			prev = traceBuf[prevOff : prevOff+2*(d-1)+1]
		}
		for k := -d; k <= d; k += 2 {
			var x int
			if d == 0 {
				x = 0
			} else {
				downX := -1
				if k < d {
					if px := prev[k+1+(d-1)]; px >= 0 && px-k <= m {
						downX = px
					}
				}
				rightX := -1
				if k > -d {
					if px := prev[k-1+(d-1)]; px >= 0 && px+1 <= n {
						rightX = px + 1
					}
				}
				if downX < 0 && rightX < 0 {
					cur[k+d] = -1
					continue
				}
				if downX >= rightX {
					x = downX
				} else {
					x = rightX
				}
			}
			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x++
				y++
			}
			cur[k+d] = x
			if x == n && y == m {
				foundD = d
				break
			}
		}
		if foundD >= 0 {
			break
		}
	}
	if foundD < 0 {
		return nil, false
	}

	ops := make([]toolDiffOp, 0, n+m)
	x, y := n, m
	for d := foundD; d > 0; d-- {
		prevOff := traceOff[d-1]
		prev := traceBuf[prevOff : prevOff+2*(d-1)+1]
		k := x - y
		downX := -1
		if k < d {
			if px := prev[k+1+(d-1)]; px >= 0 && px-k <= m {
				downX = px
			}
		}
		rightX := -1
		if k > -d {
			if px := prev[k-1+(d-1)]; px >= 0 && px+1 <= n {
				rightX = px + 1
			}
		}
		var prevK, prevX int
		if downX >= rightX {
			prevK = k + 1
			prevX = downX
		} else {
			prevK = k - 1
			prevX = rightX - 1
		}
		prevY := prevX - prevK
		for x > prevX && y > prevY {
			ops = append(ops, toolDiffOp{kind: ' ', oldIdx: x - 1, newIdx: y - 1})
			x--
			y--
		}
		if x == prevX {
			ops = append(ops, toolDiffOp{kind: '+', oldIdx: x, newIdx: y - 1})
			y--
		} else {
			ops = append(ops, toolDiffOp{kind: '-', oldIdx: x - 1, newIdx: y})
			x--
		}
	}
	for x > 0 && y > 0 {
		ops = append(ops, toolDiffOp{kind: ' ', oldIdx: x - 1, newIdx: y - 1})
		x--
		y--
	}
	for i, j := 0, len(ops)-1; i < j; i, j = i+1, j-1 {
		ops[i], ops[j] = ops[j], ops[i]
	}
	return ops, true
}
