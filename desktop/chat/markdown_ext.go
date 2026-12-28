package chat

import (
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Rycen7822/NeoWarp/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
)

const (
	DefaultOversizeParagraphBytes = 32 << 10
	openuiStreamCoalesceWindow    = 40 * time.Millisecond
)

func activeFindQuery(state *SessionState) string {
	if state == nil || state.Find == nil || !state.Find.Open.Get() {
		return ""
	}
	return strings.TrimSpace(state.Find.Query.Get())
}

func isActiveFindRow(state *SessionState, rowID string) bool {
	if state == nil || state.Find == nil || rowID == "" || !state.Find.Open.Get() {
		return false
	}
	res := state.Find.Result.Get()
	if res.Total == 0 || res.ActiveIndex < 0 || res.ActiveIndex >= len(res.Matches) {
		return false
	}
	return res.Matches[res.ActiveIndex].MessageID == rowID
}

func isMarkdownTableDelimiterLine(trimmed string) bool {
	if trimmed == "" || !strings.ContainsRune(trimmed, '-') {
		return false
	}
	s := strings.TrimSpace(trimmed)
	if strings.HasPrefix(s, "|") {
		s = s[1:]
	}
	if strings.HasSuffix(s, "|") {
		s = s[:len(s)-1]
	}
	parts := strings.Split(s, "|")
	if len(parts) == 0 {
		return false
	}
	hasDashCell := false
	for _, p := range parts {
		cell := strings.TrimSpace(p)
		if cell == "" {
			return false
		}
		if strings.HasPrefix(cell, ":") {
			cell = cell[1:]
		}
		if strings.HasSuffix(cell, ":") {
			cell = cell[:len(cell)-1]
		}
		if cell == "" {
			return false
		}
		for i := 0; i < len(cell); i++ {
			if cell[i] != '-' {
				return false
			}
		}
		hasDashCell = true
	}
	return hasDashCell
}

func isMarkdownAlertMarkerLine(trimmed string) bool {
	if !strings.HasPrefix(trimmed, ">") {
		return false
	}
	rest := strings.Trim(trimmed[1:], " \t\r")
	if len(rest) < 6 || rest[0] != '[' || rest[1] != '!' || rest[len(rest)-1] != ']' {
		return false
	}
	switch strings.ToUpper(rest[2 : len(rest)-1]) {
	case "NOTE", "TIP", "IMPORTANT", "WARNING", "CAUTION":
		return true
	}
	return false
}

func isMarkdownLinkTitle(s string) bool {
	if len(s) < 2 {
		return false
	}
	open := s[0]
	var closeCh byte
	switch open {
	case '"', '\'':
		closeCh = open
	case '(':
		closeCh = ')'
	default:
		return false
	}
	if s[len(s)-1] != closeCh {
		return false
	}
	for i := 1; i < len(s)-1; i++ {
		if s[i] == '\\' && i+1 < len(s)-1 {
			i++
			continue
		}
		if s[i] == closeCh || (open == '(' && s[i] == '(') {
			return false
		}
	}
	return true
}

type markdownFindDefs struct {
	linkRefs     map[string]struct{}
	footnotes    map[string]struct{}
	skipLines    map[int]bool
	footnotePref map[int]int
}

func (d *markdownFindDefs) hasLinkRef(label string) bool {
	if d == nil || len(d.linkRefs) == 0 || len(label) == 0 || len(label) > 999 {
		return false
	}
	norm := parser.NormalizeLabel(label)
	if norm == "" {
		return false
	}
	_, ok := d.linkRefs[norm]
	return ok
}

func (d *markdownFindDefs) hasFootnote(label string) bool {
	if d == nil || len(d.footnotes) == 0 || len(label) == 0 || len(label) > 999 {
		return false
	}
	norm := parser.NormalizeLabel(label)
	if norm == "" {
		return false
	}
	_, ok := d.footnotes[norm]
	return ok
}

type markdownSkipBlockState struct {
	inFence      bool
	fenceChar    byte
	fenceLen     int
	inMathBlock  bool
	mathCloseTok string
}

func isMarkdownFenceStart(trimmed string) bool {
	if len(trimmed) < 3 || (trimmed[0] != '`' && trimmed[0] != '~') {
		return false
	}
	ch := trimmed[0]
	cnt := 0
	for cnt < len(trimmed) && trimmed[cnt] == ch {
		cnt++
	}
	return cnt >= 3
}

func (st *markdownSkipBlockState) step(trimmed string) bool {
	if st.inFence {
		if len(trimmed) >= st.fenceLen && trimmed[0] == st.fenceChar {
			cnt := 0
			for cnt < len(trimmed) && trimmed[cnt] == st.fenceChar {
				cnt++
			}
			if cnt >= st.fenceLen && strings.TrimSpace(trimmed[cnt:]) == "" {
				st.inFence = false
			}
		}
		return true
	}
	if st.inMathBlock {
		if strings.Contains(trimmed, st.mathCloseTok) {
			st.inMathBlock = false
			st.mathCloseTok = ""
		}
		return true
	}
	if len(trimmed) >= 3 && (trimmed[0] == '`' || trimmed[0] == '~') {
		ch := trimmed[0]
		cnt := 0
		for cnt < len(trimmed) && trimmed[cnt] == ch {
			cnt++
		}
		if cnt >= 3 {
			st.inFence = true
			st.fenceChar = ch
			st.fenceLen = cnt
			return true
		}
	}
	if strings.HasPrefix(trimmed, "$$") && !strings.Contains(trimmed[2:], "$$") {
		st.inMathBlock = true
		st.mathCloseTok = "$$"
		return true
	}
	if strings.HasPrefix(trimmed, `\[`) && !strings.Contains(trimmed[2:], `\]`) {
		st.inMathBlock = true
		st.mathCloseTok = `\]`
		return true
	}
	return false
}

func stripMarkdownQuotePrefix(line string) (string, int) {
	s := strings.TrimLeft(line, " \t")
	depth := 0
	for strings.HasPrefix(s, ">") {
		depth++
		s = strings.TrimLeft(s[1:], " \t")
	}
	return strings.TrimSpace(s), depth
}

func markdownFootnoteDefPrefix(line string) (string, int, bool) {
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	for i < len(line) && line[i] == '>' {
		i++
		for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
			i++
		}
	}
	if !strings.HasPrefix(line[i:], "[^") {
		return "", 0, false
	}
	j := i + 2
	for j < len(line) && line[j] != ']' {
		switch line[j] {
		case ' ', '\t', '\r', '\n', 0:
			return "", 0, false
		}
		j++
	}
	if j == i+2 || j-i-2 > 999 || j+1 >= len(line) || line[j+1] != ':' {
		return "", 0, false
	}
	label := line[i+2 : j]
	end := j + 2
	for end < len(line) && (line[end] == ' ' || line[end] == '\t') {
		end++
	}
	return label, end, true
}

func parseMarkdownLinkDestAndTitle(rest string) (bool, bool) {
	if rest == "" {
		return false, false
	}
	if rest[0] == '<' {
		closeIdx := -1
		for k := 1; k < len(rest); k++ {
			if rest[k] == '\\' && k+1 < len(rest) {
				k++
				continue
			}
			if rest[k] == '<' {
				return false, false
			}
			if rest[k] == '>' {
				closeIdx = k
				break
			}
		}
		if closeIdx < 0 {
			return false, false
		}
		after := strings.TrimSpace(rest[closeIdx+1:])
		if after == "" {
			return false, true
		}
		return true, isMarkdownLinkTitle(after)
	}
	k := 0
	pDepth := 0
	for k < len(rest) && rest[k] != ' ' && rest[k] != '\t' {
		if rest[k] == '\\' && k+1 < len(rest) {
			k += 2
			continue
		}
		if rest[k] == '(' {
			pDepth++
			if pDepth > 32 {
				return false, false
			}
		} else if rest[k] == ')' {
			if pDepth == 0 {
				return false, false
			}
			pDepth--
		}
		k++
	}
	if k == 0 || pDepth != 0 {
		return false, false
	}
	after := strings.TrimSpace(rest[k:])
	if after == "" {
		return false, true
	}
	return true, isMarkdownLinkTitle(after)
}

func parseMarkdownLinkRefDefLines(lines []string, idx int) (string, int, bool) {
	s, quoteDepth := stripMarkdownQuotePrefix(lines[idx])
	if len(s) < 4 || s[0] != '[' {
		return "", idx, false
	}
	j := 1
	hasNonSpace := false
	for j < len(s) {
		if s[j] == '\\' && j+1 < len(s) {
			hasNonSpace = true
			j += 2
			continue
		}
		if s[j] == '[' {
			return "", idx, false
		}
		if s[j] == ']' {
			break
		}
		if s[j] != ' ' && s[j] != '\t' {
			hasNonSpace = true
		}
		j++
	}
	if !hasNonSpace || j-1 > 999 || j+1 >= len(s) || s[j] != ']' || s[j+1] != ':' {
		return "", idx, false
	}
	norm := parser.NormalizeLabel(s[1:j])
	if norm == "" {
		return "", idx, false
	}
	rest := strings.TrimSpace(s[j+2:])
	end := idx
	hasTitle := false
	if rest != "" {
		var ok bool
		hasTitle, ok = parseMarkdownLinkDestAndTitle(rest)
		if !ok {
			return "", idx, false
		}
	} else {
		if idx+1 >= len(lines) {
			return "", idx, false
		}
		if _, _, isFN := markdownFootnoteDefPrefix(lines[idx+1]); isFN {
			return "", idx, false
		}
		next, nextDepth := stripMarkdownQuotePrefix(lines[idx+1])
		if next == "" || nextDepth > quoteDepth || isMarkdownFenceStart(next) || isMarkdownThematicBreakLine(next) {
			return "", idx, false
		}
		var ok bool
		hasTitle, ok = parseMarkdownLinkDestAndTitle(next)
		if !ok {
			return "", idx, false
		}
		end = idx + 1
	}
	if !hasTitle && end+1 < len(lines) {
		titleLine, titleDepth := stripMarkdownQuotePrefix(lines[end+1])
		if titleDepth <= quoteDepth && isMarkdownLinkTitle(titleLine) {
			end++
		}
	}
	return norm, end, true
}

func collectMarkdownFindDefs(lines []string) markdownFindDefs {
	var defs markdownFindDefs
	var blockState markdownSkipBlockState
	for li := 0; li < len(lines); li++ {
		ln := lines[li]
		trimmed := strings.TrimLeft(ln, " \t")
		if blockState.step(trimmed) {
			continue
		}
		if label, prefEnd, ok := markdownFootnoteDefPrefix(ln); ok {
			if norm := parser.NormalizeLabel(label); norm != "" {
				if defs.footnotes == nil {
					defs.footnotes = make(map[string]struct{})
				}
				defs.footnotes[norm] = struct{}{}
			}
			if defs.footnotePref == nil {
				defs.footnotePref = make(map[int]int)
			}
			defs.footnotePref[li] = prefEnd
			continue
		}
		if norm, endIdx, ok := parseMarkdownLinkRefDefLines(lines, li); ok {
			if defs.linkRefs == nil {
				defs.linkRefs = make(map[string]struct{})
			}
			defs.linkRefs[norm] = struct{}{}
			if defs.skipLines == nil {
				defs.skipLines = make(map[int]bool)
			}
			for k := li; k <= endIdx; k++ {
				defs.skipLines[k] = true
			}
			li = endIdx
		}
	}
	return defs
}

func isMarkdownThematicBreakLine(trimmed string) bool {
	if len(trimmed) < 3 {
		return false
	}
	ch := trimmed[0]
	if ch != '-' && ch != '*' && ch != '_' {
		return false
	}
	cnt := 0
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] == ch {
			cnt++
		} else if trimmed[i] != ' ' && trimmed[i] != '\t' {
			return false
		}
	}
	return cnt >= 3
}

func markdownLinePrefixEnd(line string) int {
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	for i < len(line) && line[i] == '>' {
		i++
		if i < len(line) && (line[i] == ' ' || line[i] == '\t') {
			i++
		}
	}
	if i < len(line) && line[i] == '#' {
		j := i
		for j < len(line) && line[j] == '#' && j-i < 6 {
			j++
		}
		if j < len(line) && (line[j] == ' ' || line[j] == '\t') {
			return j + 1
		}
	}
	if i+1 < len(line) && (line[i] == '-' || line[i] == '*' || line[i] == '+') && (line[i+1] == ' ' || line[i+1] == '\t') {
		i += 2
		if i+3 <= len(line) && (line[i:i+3] == "[ ]" || line[i:i+3] == "[x]" || line[i:i+3] == "[X]") {
			i += 3
			if i < len(line) && (line[i] == ' ' || line[i] == '\t') {
				i++
			}
		}
		return i
	}
	j := i
	for j < len(line) && line[j] >= '0' && line[j] <= '9' {
		j++
	}
	if j > i && j+1 < len(line) && (line[j] == '.' || line[j] == ')') && (line[j+1] == ' ' || line[j+1] == '\t') {
		return j + 2
	}
	return i
}

func isMarkdownEscapable(b byte) bool {
	return (b >= '!' && b <= '/') || (b >= ':' && b <= '@') || (b >= '[' && b <= '`') || (b >= '{' && b <= '~')
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func findHTMLOrAutolinkEnd(line string, start int) (int, bool) {
	if start >= len(line) || line[start] != '<' || start+2 >= len(line) {
		return 0, false
	}
	next := line[start+1]
	if strings.HasPrefix(line[start:], "<!--") {
		if rel := strings.Index(line[start+4:], "-->"); rel >= 0 {
			return start + 4 + rel + 3, true
		}
		return 0, false
	}
	closeRel := strings.IndexByte(line[start+1:], '>')
	if closeRel < 0 {
		return 0, false
	}
	end := start + 1 + closeRel + 1
	inner := line[start+1 : end-1]
	if len(inner) == 0 {
		return 0, false
	}
	if next == '!' || next == '?' {
		return end, true
	}
	if next == '/' {
		if len(inner) < 2 || !isASCIILetter(inner[1]) {
			return 0, false
		}
		j := 2
		for j < len(inner) && (isASCIILetter(inner[j]) || isASCIIDigit(inner[j]) || inner[j] == '-') {
			j++
		}
		for j < len(inner) && (inner[j] == ' ' || inner[j] == '\t') {
			j++
		}
		return end, j == len(inner)
	}
	if !isASCIILetter(next) {
		return 0, false
	}
	if !strings.ContainsAny(inner, " \t<") {
		if colon := strings.IndexByte(inner, ':'); colon >= 2 && colon <= 32 {
			validScheme := true
			for k := 1; k < colon; k++ {
				ch := inner[k]
				if !isASCIILetter(ch) && !isASCIIDigit(ch) && ch != '+' && ch != '.' && ch != '-' {
					validScheme = false
					break
				}
			}
			if validScheme {
				return end, true
			}
		}
		if at := strings.IndexByte(inner, '@'); at > 0 && at < len(inner)-1 {
			return end, true
		}
	}
	j := 1
	for j < len(inner) && (isASCIILetter(inner[j]) || isASCIIDigit(inner[j]) || inner[j] == '-') {
		j++
	}
	if j == len(inner) || (inner[j] == '/' && j+1 == len(inner)) {
		return end, true
	}
	if inner[j] != ' ' && inner[j] != '\t' {
		return 0, false
	}
	if strings.ContainsRune(inner[j:], '<') {
		return 0, false
	}
	return end, true
}

func injectFindMarks(src, query string) string {
	q := strings.TrimSpace(query)
	if src == "" || q == "" {
		return src
	}
	qLow := strings.ToLower(q)
	qASCII := isASCIIString(qLow)
	if _, _, ok := findFirstSubstringFold(src, qLow, qASCII); !ok {
		return src
	}

	var out strings.Builder
	out.Grow(len(src) + 32)
	lines := strings.Split(src, "\n")
	defs := collectMarkdownFindDefs(lines)
	var blockState markdownSkipBlockState
	for li, ln := range lines {
		if li > 0 {
			out.WriteByte('\n')
		}
		trimmed := strings.TrimLeft(ln, " \t")
		if blockState.step(trimmed) {
			out.WriteString(ln)
			continue
		}
		if defs.skipLines[li] || isMarkdownTableDelimiterLine(trimmed) ||
			isMarkdownThematicBreakLine(trimmed) || isMarkdownAlertMarkerLine(trimmed) {
			out.WriteString(ln)
			continue
		}
		if prefEnd, ok := defs.footnotePref[li]; ok {
			out.WriteString(ln[:prefEnd])
			writeFindMarkedLine(&out, ln[prefEnd:], qLow, qASCII, false, &defs)
			continue
		}
		isTableRow := strings.ContainsRune(ln, '|') && (strings.HasPrefix(trimmed, "|") ||
			(li+1 < len(lines) && isMarkdownTableDelimiterLine(strings.TrimLeft(lines[li+1], " \t"))) ||
			(li > 0 && isMarkdownTableDelimiterLine(strings.TrimLeft(lines[li-1], " \t"))))
		writeFindMarkedLine(&out, ln, qLow, qASCII, isTableRow, &defs)
	}
	return out.String()
}

func hasClosedMarkdownParen(line string, start int) bool {
	if start >= len(line) || line[start] != '(' {
		return false
	}
	depth := 1
	for k := start + 1; k < len(line) && depth > 0; k++ {
		if line[k] == '\\' && k+1 < len(line) {
			k++
			continue
		}
		if line[k] == '(' {
			depth++
		} else if line[k] == ')' {
			depth--
		}
	}
	return depth == 0
}

func scanMarkdownBracketLabel(line string, start int) (string, int, bool) {
	if start >= len(line) || line[start] != '[' {
		return "", 0, false
	}
	j := start + 1
	for j < len(line) {
		if line[j] == '\\' && j+1 < len(line) {
			j += 2
			continue
		}
		if line[j] == '[' {
			return "", 0, false
		}
		if line[j] == ']' {
			return line[start+1 : j], j + 1, true
		}
		j++
	}
	return "", 0, false
}

func writeFindMarkedLine(out *strings.Builder, line, qLow string, qASCII, isTableRow bool, defs *markdownFindDefs) {
	if _, _, ok := findFirstSubstringFold(line, qLow, qASCII); !ok {
		out.WriteString(line)
		return
	}
	prefixEnd := markdownLinePrefixEnd(line)
	if prefixEnd > 0 {
		out.WriteString(line[:prefixEnd])
	}
	segStart := prefixEnd
	flushPlain := func(end int) {
		if end <= segStart {
			return
		}
		seg := line[segStart:end]
		_, ranges := findAllSubstringRangesFoldInto(seg, qLow, qASCII, nil)
		if len(ranges) == 0 {
			out.WriteString(seg)
			return
		}
		cursor := 0
		for _, rg := range ranges {
			if rg[0] < cursor || rg[1] > len(seg) {
				continue
			}
			out.WriteString(seg[cursor:rg[0]])
			out.WriteString("<mark>")
			out.WriteString(seg[rg[0]:rg[1]])
			out.WriteString("</mark>")
			cursor = rg[1]
		}
		out.WriteString(seg[cursor:])
	}

	i := prefixEnd
	for i < len(line) {
		switch line[i] {
		case '|':
			if isTableRow {
				flushPlain(i)
				out.WriteByte('|')
				i++
				segStart = i
				continue
			}
			i++
		case '`':
			flushPlain(i)
			ticks := 0
			for i+ticks < len(line) && line[i+ticks] == '`' {
				ticks++
			}
			closePos := -1
			j := i + ticks
			for j < len(line) {
				if line[j] == '`' {
					c := 0
					for j+c < len(line) && line[j+c] == '`' {
						c++
					}
					if c == ticks {
						closePos = j + c
						break
					}
					j += c
					continue
				}
				j++
			}
			if closePos < 0 {
				out.WriteString(line[i : i+ticks])
				i += ticks
				segStart = i
				continue
			}
			span := line[i:closePos]
			if len(span) > 2*ticks {
				if _, _, matched := findFirstSubstringFold(span[ticks:len(span)-ticks], qLow, qASCII); matched {
					out.WriteString("<mark>")
					out.WriteString(span)
					out.WriteString("</mark>")
				} else {
					out.WriteString(span)
				}
			} else {
				out.WriteString(span)
			}
			i = closePos
			segStart = i
		case '$':
			if end, ok := findInlineMathSpanEnd(line, i); ok {
				flushPlain(i)
				out.WriteString(line[i:end])
				i = end
				segStart = i
				continue
			}
			i++
		case '\\':
			if i+1 < len(line) && (line[i+1] == '(' || line[i+1] == '[') {
				closer := `\)`
				if line[i+1] == '[' {
					closer = `\]`
				}
				if rel := strings.Index(line[i+2:], closer); rel >= 0 {
					flushPlain(i)
					end := i + 2 + rel + 2
					out.WriteString(line[i:end])
					i = end
					segStart = i
					continue
				}
			}
			if i+1 < len(line) && isMarkdownEscapable(line[i+1]) {
				flushPlain(i)
				out.WriteString(line[i : i+2])
				i += 2
				segStart = i
				continue
			}
			i++
		case '<':
			if end, ok := findHTMLOrAutolinkEnd(line, i); ok {
				flushPlain(i)
				out.WriteString(line[i:end])
				i = end
				segStart = i
				continue
			}
			i++
		case ':':
			if end, ok := findFollowUpDirectiveSpanEnd(line, i); ok {
				flushPlain(i)
				out.WriteString(line[i:end])
				i = end
				segStart = i
				continue
			}
			i++
		case '!':
			if end, ok := findMarkdownImageSpanEnd(line, i, defs); ok {
				flushPlain(i)
				out.WriteString(line[i:end])
				i = end
				segStart = i
				continue
			}
			i++
		case '[':
			j := i + 1
			for j < len(line) {
				if line[j] == '\\' && j+1 < len(line) {
					j += 2
					continue
				}
				if line[j] == '[' || line[j] == ']' || (isTableRow && line[j] == '|') {
					break
				}
				j++
			}
			if j > i+1 && j < len(line) && line[j] == ']' {
				if j+2 < len(line) && line[j+1] == '[' && line[j+2] == ']' {
					flushPlain(i)
					out.WriteString(line[i : j+3])
					i = j + 3
					segStart = i
					continue
				}
				inner := line[i+1 : j]
				followedByInline := j+1 < len(line) && hasClosedMarkdownParen(line, j+1)
				nextLabel, _, followedByBracket := scanMarkdownBracketLabel(line, j+1)
				if !followedByInline && !followedByBracket && defs.hasLinkRef(inner) {
					flushPlain(i)
					out.WriteString(line[i : j+1])
					i = j + 1
					segStart = i
					continue
				}
				isFullRef := followedByBracket && defs.hasLinkRef(nextLabel)
				if !followedByInline && !isFullRef && len(inner) > 1 && inner[0] == '^' && defs.hasFootnote(inner[1:]) {
					flushPlain(i)
					out.WriteString(line[i : j+1])
					i = j + 1
					segStart = i
					continue
				}
			}
			i++
		case ']':
			if i+1 < len(line) && line[i+1] == '(' {
				flushPlain(i)
				depth := 1
				j := i + 2
				for j < len(line) && depth > 0 {
					if line[j] == '\\' && j+1 < len(line) {
						j += 2
						continue
					}
					if line[j] == '(' {
						depth++
					} else if line[j] == ')' {
						depth--
					}
					j++
				}
				out.WriteString(line[i:j])
				i = j
				segStart = i
				continue
			}
			if i+1 < len(line) && line[i+1] == '[' {
				j := i + 2
				closed := false
				for j < len(line) {
					if line[j] == '\\' && j+1 < len(line) {
						j += 2
						continue
					}
					if line[j] == '[' {
						break
					}
					if line[j] == ']' {
						j++
						closed = true
						break
					}
					j++
				}
				if closed {
					flushPlain(i)
					out.WriteString(line[i:j])
					i = j
					segStart = i
					continue
				}
			}
			i++
		default:
			i++
		}
	}
	flushPlain(len(line))
}

func findFollowUpDirectiveSpanEnd(line string, start int) (int, bool) {
	const prefix = ":followup["
	if !strings.HasPrefix(line[start:], prefix) {
		return 0, false
	}
	pos := start + len(prefix)
	labelEnd := strings.IndexByte(line[pos:], ']')
	if labelEnd < 0 {
		return 0, false
	}
	next := pos + labelEnd + 1
	if next < len(line) && line[next] == '{' {
		if _, endPos, ok := parseFollowUpAttrBlock(line, next); ok {
			next = endPos
		}
	}
	return next, true
}

func findMarkdownImageSpanEnd(line string, start int, defs *markdownFindDefs) (int, bool) {
	if start+1 >= len(line) || line[start] != '!' || line[start+1] != '[' {
		return 0, false
	}
	depth := 1
	hasNested := false
	j := start + 2
	for j < len(line) && depth > 0 {
		if line[j] == '\\' && j+1 < len(line) {
			j += 2
			continue
		}
		switch line[j] {
		case '[':
			depth++
			hasNested = true
		case ']':
			depth--
		}
		j++
	}
	if depth != 0 {
		return 0, false
	}
	if j < len(line) {
		switch line[j] {
		case '(':
			pDepth := 1
			k := j + 1
			for k < len(line) && pDepth > 0 {
				if line[k] == '\\' && k+1 < len(line) {
					k += 2
					continue
				}
				switch line[k] {
				case '(':
					pDepth++
				case ')':
					pDepth--
				}
				k++
			}
			if pDepth == 0 {
				return k, true
			}
		case '[':
			k := j + 1
			for k < len(line) {
				if line[k] == '\\' && k+1 < len(line) {
					k += 2
					continue
				}
				if line[k] == '[' {
					break
				}
				if line[k] == ']' {
					return k + 1, true
				}
				k++
			}
		}
	}
	if !hasNested && defs.hasLinkRef(line[start+2:j-1]) {
		return j, true
	}
	return 0, false
}

func renderFindHighlightedText(text, query string, baseStyle s.Attr, highlightBG s.Color) {
	q := strings.TrimSpace(query)
	if q == "" || text == "" {
		ui.Text(text).Style(baseStyle)
		return
	}
	qLow := strings.ToLower(q)
	qASCII := isASCIIString(qLow)
	_, ranges := findAllSubstringRangesFoldInto(text, qLow, qASCII, nil)
	if len(ranges) == 0 {
		ui.Text(text).Style(baseStyle)
		return
	}
	spans := make([]ui.Span, 0, len(ranges)*2+1)
	cursor := 0
	hlStyle := s.Of(s.Background(highlightBG), s.Radius(2))
	for _, rg := range ranges {
		if rg[0] < cursor || rg[1] > len(text) {
			continue
		}
		if rg[0] > cursor {
			spans = append(spans, ui.Span{Text: text[cursor:rg[0]]})
		}
		spans = append(spans, ui.Span{Text: text[rg[0]:rg[1]], Style: hlStyle})
		cursor = rg[1]
	}
	if cursor < len(text) {
		spans = append(spans, ui.Span{Text: text[cursor:]})
	}
	ui.Spans(spans).Style(baseStyle)
}

type taskToggleAction interface {
	ToggleTask(rowID string, line int, checked bool)
}

type promptSendAction interface {
	SendPrompt(prompt string)
}

type FollowUpChip struct {
	Label  string
	Prompt string
}

func SplitCarouselSlides(src string) []string {
	if strings.TrimSpace(src) == "" {
		return nil
	}
	var slides []string
	var cur strings.Builder
	flush := func() {
		if trimmed := strings.TrimSpace(cur.String()); trimmed != "" {
			slides = append(slides, trimmed)
		}
		cur.Reset()
	}
	for _, rawLine := range strings.Split(src, "\n") {
		line := strings.TrimSuffix(rawLine, "\r")
		if strings.EqualFold(strings.TrimSpace(line), "<!-- slide -->") {
			flush()
			continue
		}
		if cur.Len() > 0 {
			cur.WriteByte('\n')
		}
		cur.WriteString(line)
	}
	flush()
	return slides
}

// ParseFollowUpDirectives extracts :followup[Label]{prompt="..."} chips and strips them from src.
func ParseFollowUpDirectives(src string) (string, []FollowUpChip) {
	if !strings.Contains(src, ":followup[") {
		return src, nil
	}
	var out strings.Builder
	var chips []FollowUpChip
	i := 0
	for i < len(src) {
		rel := strings.Index(src[i:], ":followup[")
		if rel < 0 {
			out.WriteString(src[i:])
			break
		}
		out.WriteString(src[i : i+rel])
		pos := i + rel + len(":followup[")
		labelEnd := strings.IndexByte(src[pos:], ']')
		if labelEnd < 0 {
			out.WriteString(src[i+rel:])
			break
		}
		label := strings.TrimSpace(src[pos : pos+labelEnd])
		next := pos + labelEnd + 1
		prompt := label
		if next < len(src) && src[next] == '{' {
			if val, endPos, ok := parseFollowUpAttrBlock(src, next); ok {
				if val != "" {
					prompt = val
				}
				next = endPos
			}
		}
		if label != "" {
			chips = append(chips, FollowUpChip{Label: label, Prompt: prompt})
		}
		i = next
	}
	return strings.TrimSpace(out.String()), chips
}

func parseFollowUpAttrBlock(src string, start int) (string, int, bool) {
	if start >= len(src) || src[start] != '{' {
		return "", start, false
	}
	i := start + 1
	inQuote := byte(0)
	for i < len(src) {
		ch := src[i]
		if inQuote != 0 {
			if ch == '\\' && i+1 < len(src) {
				i += 2
				continue
			}
			if ch == inQuote {
				inQuote = 0
			}
			i++
			continue
		}
		if ch == '"' || ch == '\'' {
			inQuote = ch
			i++
			continue
		}
		if ch == '}' {
			body := strings.TrimSpace(src[start+1 : i])
			return extractFollowUpPromptValue(body), i + 1, true
		}
		i++
	}
	return "", start, false
}

func extractFollowUpPromptValue(body string) string {
	low := strings.ToLower(body)
	idx := strings.Index(low, "prompt=")
	if idx < 0 {
		return ""
	}
	rest := strings.TrimSpace(body[idx+len("prompt="):])
	if rest == "" {
		return ""
	}
	if rest[0] == '"' || rest[0] == '\'' {
		q := rest[0]
		var b strings.Builder
		for i := 1; i < len(rest); i++ {
			if rest[i] == '\\' && i+1 < len(rest) {
				b.WriteByte(rest[i+1])
				i++
				continue
			}
			if rest[i] == q {
				break
			}
			b.WriteByte(rest[i])
		}
		return strings.TrimSpace(b.String())
	}
	if sp := strings.IndexAny(rest, " \t"); sp >= 0 {
		return strings.TrimSpace(rest[:sp])
	}
	return strings.TrimSpace(rest)
}

// ToggleMarkdownTaskLine toggles the 1-based task checkbox line in src.
func ToggleMarkdownTaskLine(src string, line int, checked bool) string {
	if line < 1 || src == "" {
		return src
	}
	lines := strings.Split(src, "\n")
	if line > len(lines) {
		return src
	}
	idx := line - 1
	ln := lines[idx]
	want := "[ ]"
	if checked {
		want = "[x]"
	}
	for _, old := range []string{"[ ]", "[x]", "[X]"} {
		if pos := strings.Index(ln, old); pos >= 0 {
			lines[idx] = ln[:pos] + want + ln[pos+len(old):]
			return strings.Join(lines, "\n")
		}
	}
	return src
}

func buildChatTaskHandler(opts *markdown.Options, actions ChatActions) func(line int, checked bool) {
	return buildChatTaskHandlerFor(opts, actions, "", 0)
}

func buildChatTaskHandlerFor(
	opts *markdown.Options,
	actions ChatActions,
	overrideRowID string,
	overrideBaseLine int,
) func(line int, checked bool) {
	return func(line int, checked bool) {
		baseLine := overrideBaseLine
		if baseLine < 1 {
			baseLine = lookupMarkdownBaseLine(opts)
		}
		fullLine := baseLine - 1 + line
		st := lookupMarkdownLightboxState(opts)
		rowID := overrideRowID
		if rowID == "" {
			rowID = lookupMarkdownRowID(opts)
		}
		if st != nil && rowID != "" {
			if row := st.Row(rowID); row != nil && row.Text != nil {
				cur := row.Text.Peek()
				if next := ToggleMarkdownTaskLine(cur, fullLine, checked); next != cur {
					row.Text.Set(next)
				}
			}
		}
		if tt, ok := actions.(taskToggleAction); ok {
			tt.ToggleTask(rowID, fullLine, checked)
		}
		if st != nil && st.OnTaskToggle != nil {
			st.OnTaskToggle(rowID, fullLine, checked)
		}
	}
}

func shallowRowMarkdownOptions(
	t kit.Tokens,
	base *markdown.Options,
	actions ChatActions,
	rowID string,
	baseLine int,
) *markdown.Options {
	if base == nil || (rowID == "" && baseLine <= 1) {
		return base
	}
	if baseLine < 1 {
		baseLine = 1
	}
	return &markdown.Options{
		Theme:              base.Theme,
		Extensions:         base.Extensions,
		PreserveLineBreaks: base.PreserveLineBreaks,
		OnLink:             base.OnLink,
		LinkMenu:           base.LinkMenu,
		Preview:            base.Preview,
		LinkIcon:           base.LinkIcon,
		LinkColor:          base.LinkColor,
		OnTask:             buildChatTaskHandlerFor(base, actions, rowID, baseLine),
		Resolve:            base.Resolve,
		CodeLink:           base.CodeLink,
		Anchor:             base.Anchor,
		AnchorBlock:        base.AnchorBlock,
		LoadImage:          base.LoadImage,
		CodeBlock: func(b *markdown.CodeBlockView) {
			renderChatCodeBlockFor(t, base, b, actions, false, rowID, baseLine)
		},
		Code:           base.Code,
		WrapCode:       base.WrapCode,
		Math:           base.Math,
		InlineMath:     base.InlineMath,
		HTML:           base.HTML,
		Block:          base.Block,
		Reveal:         base.Reveal,
		ShareSelection: base.ShareSelection,
	}
}

func textNeedsPerRowMarkdownHooks(raw string) bool {
	if raw == "" {
		return false
	}
	return strings.Contains(raw, "```") ||
		strings.Contains(raw, "~~~") ||
		strings.Contains(raw, "[ ]") ||
		strings.Contains(raw, "[x]") ||
		strings.Contains(raw, "[X]") ||
		strings.Contains(raw, "[!")
}

func hasOversizeMarkdownBlock(raw string, maxBytes int) bool {
	if len(raw) <= maxBytes {
		return false
	}
	segs := declarative.DowngradeOversizeMarkdown(raw, maxBytes)
	for _, seg := range segs {
		if seg.Kind == declarative.SegmentPlainDowngraded {
			return true
		}
	}
	return false
}

func cloneMarkdownOptionsForSlice(
	t kit.Tokens,
	base *markdown.Options,
	actions ChatActions,
	scale int,
	baseLine int,
) *markdown.Options {
	if base == nil {
		return nil
	}
	out := cloneMarkdownOptions(base)
	registerChatMarkdownMeta(out, scale)
	bindMarkdownBaseLine(out, baseLine)
	if st := lookupMarkdownLightboxState(base); st != nil {
		BindChatMarkdownLightbox(out, st)
	}
	if rid := lookupMarkdownRowID(base); rid != "" {
		bindMarkdownRowID(out, rid)
	}
	cache, loader := lookupMarkdownImageLoader(base)
	bindMarkdownImageLoader(out, cache, loader)
	out.OnTask = buildChatTaskHandler(out, actions)
	out.Block = buildChatBlockHandler(t, out, actions, cache, loader)
	if out.CodeBlock != nil {
		out.CodeBlock = func(b *markdown.CodeBlockView) {
			renderChatCodeBlock(t, out, b, actions, false)
		}
	}
	if len(base.Code) > 0 {
		rebound := buildChatCodeFenceHandlers(t, out, actions)
		filtered := make(map[string]func(*markdown.CodeBlockView), len(base.Code))
		for k, orig := range base.Code {
			if fn, ok := rebound[k]; ok {
				filtered[k] = fn
			} else {
				filtered[k] = orig
			}
		}
		out.Code = filtered
	}
	return out
}

func buildChatBlockHandler(
	t kit.Tokens,
	opts *markdown.Options,
	actions ChatActions,
	cache *ImageLRU,
	loadImage func(url string) (ui.ImageSource, error),
) func(d *parser.Document, i int) bool {
	return func(d *parser.Document, i int) bool {
		if d == nil {
			return false
		}
		b := d.Block(i)
		switch b.Kind {
		case parser.Table:
			return renderChatMarkdownTable(t, opts, d, i)
		case parser.Quote:
			if b.Alert != parser.NoAlert {
				return renderChatAlertBlock(t, opts, actions, cache, loadImage, d, i)
			}
			return false
		case parser.Paragraph:
			if renderChatFollowUpBlock(t, opts, actions, d, i) {
				return true
			}
			return renderChatMarkdownImageBlock(t, opts, cache, loadImage, d, i)
		default:
			return false
		}
	}
}

func alertStyleForKind(ct chatTokens, a parser.Alert) (s.Color, string) {
	switch a {
	case parser.AlertTip:
		return ct.SuccessInk, icons.Zap
	case parser.AlertImportant:
		p := ct.Tokens.Palette
		bg := p.Surface1
		if bg.A == 0 {
			bg = p.Raw.Background
		}
		col := kit.Color(theme.ForegroundColorWithMinimumContrast(p.Raw.ANSI.Normal.Magenta, bg, theme.MinContrastText))
		return col, icons.CheckCircle
	case parser.AlertWarning:
		return ct.WarnInk, icons.AlertTriangle
	case parser.AlertCaution:
		return ct.ErrorInk, icons.ShieldAlert
	default:
		return ct.LinkInk, icons.Info
	}
}

func extractAlertBodyMarkdown(d *parser.Document, i int) (string, int) {
	b := d.Block(i)
	src := d.Source()
	if b.Start < 0 || b.End > len(src) || b.Start >= b.End {
		return "", 1
	}
	blockStartLine := 1 + strings.Count(src[:b.Start], "\n")
	raw := src[b.Start:b.End]
	lines := strings.Split(raw, "\n")
	out := make([]string, 0, len(lines))
	skippedMarker := false
	skippedLines := 0
	for _, ln := range lines {
		ln = strings.TrimSuffix(ln, "\r")
		trimmed := strings.TrimLeft(ln, " \t")
		if strings.HasPrefix(trimmed, ">") {
			trimmed = strings.TrimPrefix(trimmed, ">")
			if strings.HasPrefix(trimmed, " ") {
				trimmed = trimmed[1:]
			}
		}
		if !skippedMarker {
			cand := strings.TrimSpace(trimmed)
			if strings.HasPrefix(cand, "[!") && strings.HasSuffix(cand, "]") {
				skippedMarker = true
				skippedLines++
				continue
			}
		}
		if len(out) == 0 && strings.TrimSpace(trimmed) == "" {
			skippedLines++
			continue
		}
		out = append(out, trimmed)
	}
	return strings.TrimRightFunc(strings.Join(out, "\n"), unicode.IsSpace), blockStartLine + skippedLines
}

func renderChatAlertBlock(
	t kit.Tokens,
	opts *markdown.Options,
	actions ChatActions,
	cache *ImageLRU,
	loadImage func(url string) (ui.ImageSource, error),
	d *parser.Document,
	i int,
) bool {
	b := d.Block(i)
	if b.Alert == parser.NoAlert {
		return false
	}
	scale := currentMarkdownScale(opts, DefaultFontScale)
	ct := resolveChatTokens(t, scale)
	accent, iconName := alertStyleForKind(ct, b.Alert)
	bodyMD, relStartLine := extractAlertBodyMarkdown(d, i)
	innerBaseLine := lookupMarkdownBaseLine(opts) - 1 + relStartLine

	innerOpts := cloneMarkdownOptionsForSlice(t, opts, actions, scale, innerBaseLine)
	if innerOpts != nil && (cache != nil || loadImage != nil) {
		bindMarkdownImageLoader(innerOpts, cache, loadImage)
		innerOpts.Block = buildChatBlockHandler(t, innerOpts, actions, cache, loadImage)
	}

	tintAlpha := float32(0.08)
	if ct.IsLight {
		tintAlpha = 0.06
	}
	ui.Row().Role(ui.RoleRegion).Label("Alert "+b.Alert.String()).Style(
		s.Width(s.Fill),
		s.Align(s.Stretch),
		s.Radius(ChatRadiusMD),
		s.Background(accent.Alpha(tintAlpha)),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(accent.Alpha(0.28)),
		s.Overflow(s.Clip),
	).Children(func() {
		ui.Box().Style(
			s.Width(3),
			s.Background(accent),
			s.NoShrink(true),
		)
		ui.Column().Style(
			s.Grow(1),
			s.MinWidth(0),
			s.Gap(4),
			s.Padding(10, 12),
		).Children(func() {
			ui.Row().Style(
				s.Align(s.Center),
				s.Gap(6),
				s.TextColor(accent),
			).Children(func() {
				icons.Render(iconName, 14)
				ui.Text(b.Alert.String()).Style(
					ct.sansStyle(ct.UISize, s.Semibold),
					s.TextColor(accent),
					s.NoWrap(true),
				)
			})
			if bodyMD != "" {
				markdown.View(bodyMD, innerOpts).Style(s.Width(s.Fill))
			}
		})
	})
	return true
}

func dispatchFollowUpPrompt(opts *markdown.Options, actions ChatActions, prompt string) {
	st := lookupMarkdownLightboxState(opts)
	if st != nil && st.OnFollowUp != nil {
		st.OnFollowUp(prompt)
		return
	}
	if cb, ok := actions.(*CallbackActions); ok {
		if cb.OnSendPrompt != nil {
			cb.OnSendPrompt(prompt)
			return
		}
		if cb.OnSend != nil {
			cb.Send(SendPayload{Text: prompt})
			return
		}
		if st != nil && st.Draft != nil {
			st.Draft.Set(prompt)
		}
		return
	}
	if ps, ok := actions.(promptSendAction); ok {
		ps.SendPrompt(prompt)
		return
	}
	if actions != nil {
		actions.Send(SendPayload{Text: prompt})
		return
	}
	if st != nil && st.Draft != nil {
		st.Draft.Set(prompt)
	}
}

func renderChatFollowUpBlock(
	t kit.Tokens,
	opts *markdown.Options,
	actions ChatActions,
	d *parser.Document,
	i int,
) bool {
	b := d.Block(i)
	src := d.Source()
	if b.Start < 0 || b.End > len(src) || b.Start >= b.End {
		return false
	}
	raw := src[b.Start:b.End]
	if !strings.Contains(raw, ":followup[") {
		return false
	}
	cleaned, chips := ParseFollowUpDirectives(raw)
	if len(chips) == 0 {
		return false
	}

	ct := resolveChatTokens(t, currentMarkdownScale(opts, DefaultFontScale))
	ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
		if cleaned != "" {
			proseOpts := cloneMarkdownOptions(opts)
			if proseOpts != nil {
				proseOpts.Block = nil
				registerChatMarkdownMeta(proseOpts, currentMarkdownScale(opts, DefaultFontScale))
				if st := lookupMarkdownLightboxState(opts); st != nil {
					BindChatMarkdownLightbox(proseOpts, st)
				}
			}
			markdown.View(cleaned, proseOpts).Style(s.Width(s.Fill))
		}
		ui.Row().Role(ui.RoleGroup).Label("Follow-up suggestions").Style(
			s.Width(s.Fill),
			s.Wrap(true),
			s.Gap(6),
			s.Align(s.Center),
		).Children(func() {
			for _, item := range chips {
				chip := item
				btn := ui.ButtonBase().Label(chip.Label).Style(
					s.Height(28),
					s.Padding(0, 10),
					s.Gap(6),
					s.Radius(kit.RadiusMD),
					s.Background(ct.CodeBG),
					s.BorderWidth(ct.BorderWidth),
					s.BorderColor(ct.HairlineStrong),
					s.TextColor(ct.StrongInk),
					s.Align(s.Center),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(ct.ActiveBG), s.BorderColor(ct.LinkInk)),
					kit.ButtonPressMotion(),
				)
				btn.OnClick(func() {
					dispatchFollowUpPrompt(opts, actions, chip.Prompt)
				})
				btn.Children(func() {
					ui.Text(chip.Label).Style(
						ct.sansStyle(ct.CaptionSize, s.Medium),
						s.TextColor(ct.StrongInk),
						s.NoWrap(true),
					)
					ui.Box().Style(s.TextColor(ct.MutedInk), s.NoShrink(true)).Children(func() {
						icons.Render(icons.ArrowUpRight, 12)
					})
				})
			}
		})
	})
	return true
}

type BodySegmentKind uint8

const (
	BodySegmentMarkdown BodySegmentKind = iota
	BodySegmentOpenUI
	BodySegmentOpenUIPatch
)

type BodySegment struct {
	Kind      BodySegmentKind
	Text      string
	TargetID  string
	Closed    bool
	StartLine int
}

func parseOpenUIPatchTarget(info string) string {
	for _, tok := range strings.Fields(info) {
		if len(tok) <= len("target=") || !strings.EqualFold(tok[:len("target=")], "target=") {
			continue
		}
		val := strings.TrimSpace(tok[len("target="):])
		if len(val) >= 2 &&
			((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = strings.TrimSpace(val[1 : len(val)-1])
		}
		if val != "" {
			return val
		}
	}
	return ""
}

func parseBacktickFence(line string) (ticks int, rest string, ok bool) {
	trimmed := strings.TrimLeft(line, " \t")
	for ticks < len(trimmed) && trimmed[ticks] == '`' {
		ticks++
	}
	if ticks < 3 {
		return 0, "", false
	}
	rest = trimmed[ticks:]
	if strings.Contains(rest, "```") {
		return 0, "", false
	}
	return ticks, rest, true
}

func advanceOpenUIQuote(line string, quote byte) byte {
	esc := false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if quote != 0 {
			if esc {
				esc = false
				continue
			}
			if ch == '\\' {
				esc = true
				continue
			}
			if ch == quote {
				quote = 0
			}
			continue
		}
		if ch == '#' || (ch == '/' && i+1 < len(line) && line[i+1] == '/') {
			break
		}
		if ch == '"' || ch == '\'' {
			quote = ch
		}
	}
	return quote
}

func containsOpenUILowerASCII(s string) bool {
	const needle = "openui"
	n := len(s)
	if n < len(needle) {
		return false
	}
	limit := n - len(needle)
	for i := 0; i <= limit; i++ {
		c := s[i]
		if c != 'o' && c != 'O' {
			continue
		}
		if (s[i+1]|0x20) == 'p' &&
			(s[i+2]|0x20) == 'e' &&
			(s[i+3]|0x20) == 'n' &&
			(s[i+4]|0x20) == 'u' &&
			(s[i+5]|0x20) == 'i' {
			return true
		}
	}
	return false
}

// SplitOpenUISegments splits raw around fenced ```openui and ```openui-patch blocks (ignoring ```openui-js).
func SplitOpenUISegments(raw string) []BodySegment {
	if !strings.Contains(raw, "```") {
		if raw == "" {
			return nil
		}
		return []BodySegment{{Kind: BodySegmentMarkdown, Text: raw, StartLine: 1}}
	}
	norm := raw
	if strings.Contains(norm, "\r\n") {
		norm = strings.ReplaceAll(norm, "\r\n", "\n")
	}
	if !containsOpenUIFence(norm) {
		trimmedLeft := strings.TrimLeftFunc(norm, unicode.IsSpace)
		leadingLines := strings.Count(norm[:len(norm)-len(trimmedLeft)], "\n")
		trimmed := strings.TrimRightFunc(trimmedLeft, unicode.IsSpace)
		if trimmed == "" {
			return nil
		}
		return []BodySegment{{Kind: BodySegmentMarkdown, Text: trimmed, StartLine: 1 + leadingLines}}
	}

	var segs []BodySegment
	inOpenUI := false
	openKind := BodySegmentOpenUI
	openTarget := ""
	inOtherFence := false
	openTicks := 0
	otherTicks := 0
	var quote byte

	segStart := -1
	segEnd := 0
	segStartLine := 1
	var ouiBuf strings.Builder
	useOUIBuf := false
	ouiBufStartLine := 1

	flushRange := func(kind BodySegmentKind, targetID string, closed bool) {
		if kind == BodySegmentOpenUI && useOUIBuf {
			rawStr := ouiBuf.String()
			ouiBuf.Reset()
			useOUIBuf = false
			trimmedLeft := strings.TrimLeftFunc(rawStr, unicode.IsSpace)
			leadingLines := strings.Count(rawStr[:len(rawStr)-len(trimmedLeft)], "\n")
			joined := strings.TrimRightFunc(trimmedLeft, unicode.IsSpace)
			if joined != "" {
				segs = append(segs, BodySegment{
					Kind:      kind,
					Text:      joined,
					Closed:    closed,
					StartLine: ouiBufStartLine + leadingLines,
				})
			}
			return
		}
		if segStart < 0 {
			return
		}
		rawSlice := norm[segStart:segEnd]
		trimmedLeft := strings.TrimLeftFunc(rawSlice, unicode.IsSpace)
		leadingLines := strings.Count(rawSlice[:len(rawSlice)-len(trimmedLeft)], "\n")
		joined := strings.TrimRightFunc(trimmedLeft, unicode.IsSpace)
		startLn := segStartLine + leadingLines
		segStart = -1
		if joined != "" {
			segs = append(segs, BodySegment{
				Kind:      kind,
				Text:      joined,
				TargetID:  targetID,
				Closed:    closed,
				StartLine: startLn,
			})
		}
	}

	addRange := func(start, end, lineNum int) {
		if segStart < 0 {
			segStart = start
			segStartLine = lineNum
		}
		segEnd = end
	}

	lineNum := 1
	for pos := 0; pos <= len(norm); {
		nl := strings.IndexByte(norm[pos:], '\n')
		var lineEnd int
		if nl < 0 {
			lineEnd = len(norm)
		} else {
			lineEnd = pos + nl
		}
		ln := norm[pos:lineEnd]

		if inOpenUI {
			if quote == 0 {
				if ticks, rest, ok := parseBacktickFence(ln); ok && ticks >= openTicks && strings.TrimSpace(rest) == "" {
					inOpenUI = false
					openTicks = 0
					flushRange(openKind, openTarget, true)
					openTarget = ""
					goto nextLine
				}
			}
			if useOUIBuf {
				if ouiBuf.Len() > 0 {
					ouiBuf.WriteByte('\n')
				}
				ouiBuf.WriteString(ln)
			} else {
				addRange(pos, lineEnd, lineNum)
			}
			quote = advanceOpenUIQuote(ln, quote)
		} else if inOtherFence {
			addRange(pos, lineEnd, lineNum)
			if ticks, rest, ok := parseBacktickFence(ln); ok && ticks >= otherTicks && strings.TrimSpace(rest) == "" {
				inOtherFence = false
				otherTicks = 0
			}
		} else if ticks, rest, ok := parseBacktickFence(ln); ok {
			restTrim := strings.TrimSpace(rest)
			tag := restTrim
			tail := ""
			if sp := strings.IndexAny(restTrim, " \t"); sp >= 0 {
				tag = restTrim[:sp]
				tail = strings.TrimSpace(restTrim[sp+1:])
			}
			if strings.EqualFold(tag, "openui") {
				flushRange(BodySegmentMarkdown, "", false)
				inOpenUI = true
				openKind = BodySegmentOpenUI
				openTarget = ""
				openTicks = ticks
				quote = 0
				if tail != "" {
					useOUIBuf = true
					ouiBufStartLine = lineNum
					ouiBuf.Reset()
					ouiBuf.WriteString(tail)
					quote = advanceOpenUIQuote(tail, 0)
				}
			} else if strings.EqualFold(tag, "openui-patch") {
				flushRange(BodySegmentMarkdown, "", false)
				inOpenUI = true
				openKind = BodySegmentOpenUIPatch
				openTarget = parseOpenUIPatchTarget(tail)
				openTicks = ticks
				quote = 0
			} else {
				inOtherFence = true
				otherTicks = ticks
				addRange(pos, lineEnd, lineNum)
			}
		} else {
			addRange(pos, lineEnd, lineNum)
		}

	nextLine:
		if nl < 0 {
			break
		}
		pos = lineEnd + 1
		lineNum++
	}
	if inOpenUI {
		flushRange(openKind, openTarget, false)
	} else {
		flushRange(BodySegmentMarkdown, "", false)
	}
	return segs
}

func containsOpenUIFence(raw string) bool {
	if !strings.Contains(raw, "```") || !containsOpenUILowerASCII(raw) {
		return false
	}
	inOpenUI := false
	inOtherFence := false
	openTicks := 0
	otherTicks := 0
	var quote byte

	for pos := 0; ; {
		nl := strings.IndexByte(raw[pos:], '\n')
		var ln string
		if nl < 0 {
			ln = raw[pos:]
		} else {
			ln = raw[pos : pos+nl]
		}
		if len(ln) > 0 && ln[len(ln)-1] == '\r' {
			ln = ln[:len(ln)-1]
		}

		if inOpenUI {
			if quote == 0 {
				if ticks, rest, ok := parseBacktickFence(ln); ok && ticks >= openTicks && strings.TrimSpace(rest) == "" {
					inOpenUI = false
					openTicks = 0
					goto nextLine
				}
			}
			if strings.TrimSpace(ln) != "" {
				return true
			}
			quote = advanceOpenUIQuote(ln, quote)
		} else if inOtherFence {
			if ticks, rest, ok := parseBacktickFence(ln); ok && ticks >= otherTicks && strings.TrimSpace(rest) == "" {
				inOtherFence = false
				otherTicks = 0
			}
		} else if ticks, rest, ok := parseBacktickFence(ln); ok {
			restTrim := strings.TrimSpace(rest)
			tag := restTrim
			tail := ""
			if sp := strings.IndexAny(restTrim, " \t"); sp >= 0 {
				tag = restTrim[:sp]
				tail = strings.TrimSpace(restTrim[sp+1:])
			}
			if strings.EqualFold(tag, "openui") {
				if tail != "" {
					return true
				}
				inOpenUI = true
				openTicks = ticks
				quote = 0
			} else if strings.EqualFold(tag, "openui-patch") {
				inOpenUI = true
				openTicks = ticks
				quote = 0
			} else {
				inOtherFence = true
				otherTicks = ticks
			}
		}

	nextLine:
		if nl < 0 {
			break
		}
		pos += nl + 1
	}
	return false
}

func RenderMarkdownBody(t kit.Tokens, opts *markdown.Options, row *MessageRow) {
	RenderMessageContent(t, opts, nil, row)
}

func openUILightboxHandler(state *SessionState) func(title string, doc *ui.SVG, rawPNG []byte, w, h float32) {
	if state == nil {
		return nil
	}
	return func(title string, doc *ui.SVG, rawPNG []byte, w, h float32) {
		state.OpenLightbox(&LightboxImage{
			Title:    title,
			Source:   doc,
			RawPNG:   rawPNG,
			NaturalW: w,
			NaturalH: h,
		})
	}
}

func formatQuoteAnnotateDraft(anchor, snippet, note string) string {
	header := strings.TrimSpace(snippet)
	if a := strings.TrimSpace(anchor); a != "" {
		if header != "" {
			header = "[" + a + "] " + header
		} else {
			header = "[" + a + "]"
		}
	}
	var b strings.Builder
	if header != "" {
		b.WriteString("> ")
		b.WriteString(header)
	}
	if n := strings.TrimSpace(note); n != "" {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(n)
	}
	return b.String()
}

func openUIQuoteAnnotateHandler(state *SessionState) func(anchor, snippet, note string) {
	if state == nil {
		return nil
	}
	return func(anchor, snippet, note string) {
		if state.OnQuoteAnnotate != nil {
			state.OnQuoteAnnotate(anchor, snippet, note)
			return
		}
		if state.Draft == nil {
			return
		}
		block := formatQuoteAnnotateDraft(anchor, snippet, note)
		if block == "" {
			return
		}
		cur := strings.TrimRight(state.Draft.String(), "\n")
		if cur == "" {
			state.Draft.Set(block)
			return
		}
		state.Draft.Set(cur + "\n\n" + block)
	}
}

func openUIOpenCanvasHandler(state *SessionState) func(surfaceID, title, openuiSource string) {
	if state == nil {
		return nil
	}
	return func(surfaceID, title, openuiSource string) {
		state.OpenCanvas(surfaceID, title, openuiSource)
		if state.OnCanvasPersistOpen != nil {
			state.OnCanvasPersistOpen(surfaceID, title, openuiSource)
		}
	}
}

func openUINotDrawnHandler(state *SessionState, surfaceID, sourceText string) func(diagnostics []openui.Diagnostic) {
	if state == nil || state.OnReportNotDrawn == nil {
		return nil
	}
	return func(diagnostics []openui.Diagnostic) {
		state.reportOpenUINotDrawn(surfaceID, sourceText, diagnostics)
	}
}

func openUISurfaceID(row *MessageRow, slot int) string {
	prefix := "openui"
	if row != nil && row.ID != "" {
		prefix = row.ID + ":openui"
	}
	if slot < 0 {
		return prefix
	}
	return prefix + ":" + strconv.Itoa(slot)
}

func renderOpenUIDoc(
	t kit.Tokens,
	state *SessionState,
	doc *openui.Document,
	row *MessageRow,
	slot int,
	sourceText string,
	onAction func(openui.ActionEvent),
	onBeforeToggle func(),
) {
	surfaceID := openUISurfaceID(row, slot)
	if doc == nil || doc.Root == nil {
		if doc != nil && !doc.Streaming && state != nil {
			state.reportOpenUINotDrawn(surfaceID, sourceText, doc.Errors)
		}
		return
	}
	if state != nil {
		state.clearOpenUINotDrawn(surfaceID)
	}
	var hostPaused ui.Reader[bool]
	var livePolicy ui.Reader[openui.LivePolicy]
	var toolHandler openui.ToolHandlerCtx
	if state != nil && state.EnableOpenUI {
		hostPaused = state.OpenUIHostPaused
		livePolicy = state.OpenUILivePolicy
		toolHandler = state.OpenUIToolHandler
	}
	openui.RenderDocument(openui.RenderProps{
		Tokens:            t,
		Doc:               doc,
		Runtime:           row.openuiRuntime(slot, toolHandler),
		HostPaused:        hostPaused,
		Policy:            livePolicy,
		OnAction:          onAction,
		OnBeforeToggle:    onBeforeToggle,
		OnPreviewLightbox: openUILightboxHandler(state),
		OnQuoteAnnotate:   openUIQuoteAnnotateHandler(state),
		OnOpenCanvas:      openUIOpenCanvasHandler(state),
		OnReportNotDrawn:  openUINotDrawnHandler(state, surfaceID, sourceText),
		SourceText:        sourceText,
		SurfaceID:         surfaceID,
	})
}

func renderOpenUIPatchBlock(
	t kit.Tokens,
	state *SessionState,
	scale int,
	targetID, patchText string,
	streaming, closed bool,
) {
	ct := resolveChatTokens(t, scale)
	applied := !streaming && closed && state != nil && state.EnableOpenUI && state.OnOpenUIPatchFence != nil
	label := "OpenUI patch"
	if targetID != "" {
		label = "OpenUI patch " + targetID
	}
	heading := t.T(i18n.KeyChatCanvasTitle)
	if !applied && !streaming {
		heading = "openui-patch"
	}
	if targetID != "" {
		heading += " · " + targetID
	}
	ui.Column().Role(ui.RoleGroup).Label(label).Style(
		s.Width(s.Fill),
		s.Background(ct.CodeBG),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(ct.HairlineSubtle),
		s.Radius(ChatRadiusMD),
		s.Padding(8, 10),
		s.Gap(6),
	).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			if streaming {
				renderActivitySpinner(13, ct.MutedInk, ct.HairlineSubtle)
			} else if applied {
				ui.Box().Style(s.TextColor(ct.SuccessInk), s.NoShrink(true)).Children(func() {
					icons.Render(icons.CheckCircle, 13)
				})
			} else {
				ui.Box().Style(s.TextColor(ct.MutedInk), s.NoShrink(true)).Children(func() {
					icons.Render(icons.CodeFile, 13)
				})
			}
			ui.Text(heading).Style(
				ct.sansStyle(ct.CaptionSize, s.Medium),
				s.TextColor(ct.StrongInk),
				s.SingleLine(true),
				s.Grow(1),
				s.MinWidth(0),
			)
		})
		if strings.TrimSpace(patchText) != "" {
			ui.Text(patchText).Style(
				ct.monoStyle(ct.CodeSize),
				s.TextColor(ct.BodyInk),
				s.Width(s.Fill),
			)
		}
	})
}

var chatOpenUILib = sync.OnceValue(openui.DefaultNeoWarpLibrary)

type streamSegmentSlot struct {
	index    int
	kind     BodySegmentKind
	ouiSlot  int
	targetID string
}

func renderStaticMarkdownOnly(
	t kit.Tokens,
	scale int,
	opts *markdown.Options,
	actions ChatActions,
	raw, findQ string,
	baseLine int,
) {
	renderStaticMarkdownOnlyFor(t, scale, opts, actions, "", raw, findQ, baseLine, false)
}

func renderStaticMarkdownOnlyFor(
	t kit.Tokens,
	scale int,
	opts *markdown.Options,
	actions ChatActions,
	rowID string,
	raw, findQ string,
	baseLine int,
	activeFind bool,
) {
	if raw == "" {
		return
	}
	if baseLine < 1 {
		baseLine = 1
	}
	updateMarkdownScale(t, opts, scale)
	curLine := baseLine
	for _, seg := range declarative.DowngradeOversizeMarkdown(raw, DefaultOversizeParagraphBytes) {
		if seg.Kind == declarative.SegmentPlainDowngraded {
			renderDowngradedBlock(t, scale, seg)
		} else {
			txt := seg.Text
			if findQ != "" {
				txt = injectFindMarks(txt, findQ)
			}
			segOpts := opts
			if segOpts != nil {
				needSliceMeta := findQ != "" ||
					strings.Contains(txt, "[!") ||
					strings.Contains(txt, "````carousel") ||
					strings.Contains(txt, "```carousel")
				if needSliceMeta {
					segOpts = cloneMarkdownOptionsForSlice(t, opts, actions, scale, curLine)
					if rowID != "" {
						bindMarkdownRowID(segOpts, rowID)
					}
					if findQ != "" && segOpts.Theme != nil {
						ct := resolveChatTokens(t, scale)
						if activeFind {
							segOpts.Theme.Mark = ct.FindMatchBG.Alpha(0.75)
						} else {
							segOpts.Theme.Mark = ct.FindMatchBG
						}
					}
				} else if curLine > 1 || (rowID != "" && textNeedsPerRowMarkdownHooks(txt)) {
					segOpts = shallowRowMarkdownOptions(t, opts, actions, rowID, curLine)
				}
			}
			markdown.View(txt, segOpts).Style(s.Width(s.Fill))
		}
		curLine += strings.Count(seg.Text, "\n")
	}
}

func renderStaticMessageSegments(
	t kit.Tokens,
	state *SessionState,
	scale int,
	opts *markdown.Options,
	actions ChatActions,
	row *MessageRow,
	raw string,
	onOpenUI func(openui.ActionEvent),
	onBeforeToggle func(),
) {
	if raw == "" {
		return
	}
	updateMarkdownScale(t, opts, scale)
	st := scaledChatTokens(t, scale)
	lib := chatOpenUILib()
	rowID := ""
	if row != nil {
		rowID = row.ID
	}
	ouiIdx := 0
	for _, bseg := range SplitOpenUISegments(raw) {
		if bseg.Kind == BodySegmentOpenUI {
			slot := ouiIdx
			ouiIdx++
			doc := openui.ParseBatch(lib, bseg.Text)
			renderOpenUIDoc(st, state, doc, row, slot, bseg.Text, onOpenUI, onBeforeToggle)
			continue
		}
		if bseg.Kind == BodySegmentOpenUIPatch {
			renderOpenUIPatchBlock(t, state, scale, bseg.TargetID, bseg.Text, false, bseg.Closed)
			continue
		}
		segText := bseg.Text
		segBaseLine := max(bseg.StartLine, 1)
		ui.Dynamic(func() {
			findQ := activeFindQuery(state)
			activeFind := findQ != "" && isActiveFindRow(state, rowID)
			renderStaticMarkdownOnlyFor(t, scale, opts, actions, rowID, segText, findQ, segBaseLine, activeFind)
		})
	}
}

func renderOpenUIStreamingSkeleton(t kit.Tokens, scale int) {
	ct := resolveChatTokens(t, scale)
	ui.Row().Role(ui.RoleStatus).Label("OpenUI streaming skeleton").Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(12, 14),
		s.Radius(ChatRadiusMD),
		s.Background(ct.CodeBG),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(ct.HairlineSubtle),
	).Children(func() {
		renderActivitySpinner(14, ct.MutedInk, ct.HairlineSubtle)
		ui.Text(t.T(i18n.KeyChatOpenuiStreaming)).Style(
			ct.sansStyle(ct.UISize, s.Regular),
			s.TextColor(ct.MutedInk),
			s.SingleLine(true),
		)
	})
}

func renderScaledMarkdownStream[V ui.StringValue, D ui.BoolValue](
	t kit.Tokens,
	scaleSig *ui.Signal[int],
	opts *markdown.Options,
	src V,
	done D,
) {
	if scaleSig == nil {
		markdown.Stream(src, done, opts).Style(s.Width(s.Fill))
		return
	}
	ui.Dynamic(func() {
		scale := scaleSig.Get()
		updateMarkdownScale(t, opts, scale)
		markdown.Stream(src, done, opts).Style(s.Width(s.Fill))
	})
}

func renderStreamingOpenUISegments(
	t kit.Tokens,
	state *SessionState,
	scaleSig *ui.Signal[int],
	opts *markdown.Options,
	actions ChatActions,
	row *MessageRow,
	onOpenUI func(openui.ActionEvent),
	onBeforeToggle func(),
) {
	parsedSegs := ui.NewMemoFunc(func() []BodySegment {
		return SplitOpenUISegments(row.Text.Get())
	}, slices.Equal)

	slots := ui.NewMemoFunc(func() []streamSegmentSlot {
		segs := parsedSegs.Get()
		out := make([]streamSegmentSlot, 0, len(segs))
		ouiIdx := 0
		for i, seg := range segs {
			slot := -1
			if seg.Kind == BodySegmentOpenUI {
				slot = ouiIdx
				ouiIdx++
			}
			out = append(out, streamSegmentSlot{index: i, kind: seg.Kind, ouiSlot: slot, targetID: seg.TargetID})
		}
		return out
	}, slices.Equal)

	ui.For(slots, func(sl streamSegmentSlot) streamSegmentSlot { return sl }, func(sl streamSegmentSlot) {
		segText := ui.NewMemo(func() string {
			segs := parsedSegs.Get()
			if sl.index < len(segs) {
				return segs[sl.index].Text
			}
			return ""
		})
		segClosed := ui.NewMemo(func() bool {
			segs := parsedSegs.Get()
			return sl.index < len(segs) && segs[sl.index].Closed
		})
		if sl.kind == BodySegmentOpenUIPatch {
			ui.Dynamic(func() {
				scale := DefaultFontScale
				if scaleSig != nil {
					scale = scaleSig.Get()
				}
				renderOpenUIPatchBlock(t, state, scale, sl.targetID, segText.Get(), !segClosed.Get(), segClosed.Get())
			})
			return
		}
		if sl.kind == BodySegmentOpenUI {
			rt := row.openuiRuntime(sl.ouiSlot, state.activeOpenUIToolHandler())
			sp := openui.NewStreamParser(chatOpenUILib())
			var prevTxt string
			ended := false

			feed := func(txt string) *openui.Document {
				rt.SetSourceText(txt)
				if txt == "" {
					prevTxt = ""
					ended = false
					return nil
				}
				var doc *openui.Document
				if prevTxt != "" && strings.HasPrefix(txt, prevTxt) {
					delta := txt[len(prevTxt):]
					if delta == "" {
						return sp.Snapshot()
					}
					doc = sp.WriteChunk(delta)
				} else {
					sp = openui.NewStreamParser(chatOpenUILib())
					ended = false
					doc = sp.WriteChunk(txt)
				}
				prevTxt = txt
				return doc
			}

			initTxt := segText.Peek()
			initDoc := feed(initTxt)
			if segClosed.Peek() || row.Done.Peek() {
				if finalDoc := sp.End(); finalDoc != nil {
					initDoc = finalDoc
				}
				ended = true
			}
			prevDoc := initDoc
			hasRoot := ui.NewSignal(initDoc != nil && initDoc.Root != nil)
			c := ui.Current()
			var (
				pendingTxt  string
				hasPending  bool
				cancelFlush func()
			)
			applyText := func(txt string) {
				rt.SetSourceText(txt)
				if txt == prevTxt {
					return
				}
				doc := feed(txt)
				if doc == nil || doc.Root == nil || doc == prevDoc {
					return
				}
				prevDoc = doc
				rt.SyncDocument(doc)
				if !hasRoot.Peek() {
					hasRoot.Set(true)
				}
			}
			flushPending := func() {
				if cancelFlush != nil {
					cancelFlush()
					cancelFlush = nil
				}
				if !hasPending {
					return
				}
				txt := pendingTxt
				hasPending = false
				applyText(txt)
			}
			finalizeStream := func() {
				flushPending()
				if ended {
					return
				}
				ended = true
				if finalDoc := sp.End(); finalDoc != nil {
					prevDoc = finalDoc
					rt.SyncDocument(finalDoc)
					if finalDoc.Root != nil && !hasRoot.Peek() {
						hasRoot.Set(true)
					}
				}
			}
			ui.OnCleanup(func() {
				if cancelFlush != nil {
					cancelFlush()
					cancelFlush = nil
				}
			})

			ui.Watch(segText.Get, func(txt, _ string) {
				rt.SetSourceText(txt)
				if txt == prevTxt {
					return
				}
				newLineAdded := prevTxt != "" && strings.HasPrefix(txt, prevTxt) && strings.ContainsRune(txt[len(prevTxt):], '\n')
				if c == nil || row.Done.Peek() || segClosed.Peek() || newLineAdded || !hasRoot.Peek() {
					pendingTxt = txt
					hasPending = true
					flushPending()
					if segClosed.Peek() || row.Done.Peek() {
						finalizeStream()
					}
					return
				}
				pendingTxt = txt
				hasPending = true
				if cancelFlush == nil {
					cancelFlush = c.After(openuiStreamCoalesceWindow, flushPending)
				}
			})
			ui.Watch(
				func() bool { return segClosed.Get() || row.Done.Get() },
				func(done, _ bool) {
					if done {
						if txt := segText.Peek(); txt != prevTxt {
							pendingTxt = txt
							hasPending = true
						}
						finalizeStream()
					}
				},
			)

			ui.Show(hasRoot, func() {
				ui.Dynamic(func() {
					scale := DefaultFontScale
					if scaleSig != nil {
						scale = scaleSig.Get()
					}
					doc := rt.CurrentDocument()
					if doc == nil {
						doc = initDoc
					}
					renderOpenUIDoc(
						scaledChatTokens(t, scale),
						state,
						doc,
						row,
						sl.ouiSlot,
						rt.SourceText(),
						onOpenUI,
						onBeforeToggle,
					)
				})
			}, func() {
				ui.Show(func() bool { return row.Streaming.Get() && !segClosed.Get() }, func() {
					ui.Dynamic(func() {
						scale := DefaultFontScale
						if scaleSig != nil {
							scale = scaleSig.Get()
						}
						renderOpenUIStreamingSkeleton(t, scale)
					})
				})
			})
			return
		}
		segDone := ui.NewMemo(func() bool {
			if row.Done.Get() {
				return true
			}
			segs := parsedSegs.Get()
			return sl.index < len(segs)-1
		})
		segOpts := opts
		if segOpts != nil {
			initBase := 1
			if segs := parsedSegs.Peek(); sl.index < len(segs) && segs[sl.index].StartLine > 1 {
				initBase = segs[sl.index].StartLine
			}
			scale := DefaultFontScale
			if scaleSig != nil {
				scale = scaleSig.Peek()
			}
			segOpts = cloneMarkdownOptionsForSlice(t, opts, actions, scale, initBase)
			ui.Watch(func() int {
				segs := parsedSegs.Get()
				if sl.index < len(segs) && segs[sl.index].StartLine > 0 {
					return segs[sl.index].StartLine
				}
				return 1
			}, func(bl, _ int) {
				bindMarkdownBaseLine(segOpts, bl)
			})
		}
		renderScaledMarkdownStream(t, scaleSig, segOpts, segText, segDone)
	})
}

func RenderMessageContent(t kit.Tokens, opts *markdown.Options, actions ChatActions, row *MessageRow) {
	renderMessageContentScaled(t, nil, opts, actions, row, true)
}

func renderMessageContentScaled(
	t kit.Tokens,
	state *SessionState,
	opts *markdown.Options,
	actions ChatActions,
	row *MessageRow,
	enableOpenUI bool,
) {
	if row == nil {
		return
	}
	var scaleSig *ui.Signal[int]
	var onBeforeToggle func()
	if state != nil {
		scaleSig = state.FontScale
		onBeforeToggle = state.HoldPlace
	}
	if opts != nil && state != nil {
		BindChatMarkdownLightbox(opts, state)
	}
	var cachedRowOpts *markdown.Options
	resolveRowOpts := func(raw string, streaming bool) *markdown.Options {
		if opts == nil || row.ID == "" {
			return opts
		}
		if !streaming && !textNeedsPerRowMarkdownHooks(raw) {
			return opts
		}
		if cachedRowOpts == nil {
			if strings.Contains(raw, "[!") || strings.Contains(raw, "````carousel") || strings.Contains(raw, "```carousel") {
				scale := DefaultFontScale
				if scaleSig != nil {
					scale = scaleSig.Peek()
				}
				cachedRowOpts = cloneMarkdownOptionsForSlice(t, opts, actions, scale, 1)
				bindMarkdownRowID(cachedRowOpts, row.ID)
			} else {
				cachedRowOpts = shallowRowMarkdownOptions(t, opts, actions, row.ID, 1)
			}
		}
		return cachedRowOpts
	}
	type swarmHintSplit struct {
		text    string
		showCTA bool
	}
	hintSplit := ui.NewMemo(func() swarmHintSplit {
		cleaned, hasCTA := extractSwarmBoardHint(row.Text.Get())
		return swarmHintSplit{text: cleaned, showCTA: hasCTA}
	})
	cleanedText := ui.NewMemo(func() string {
		return hintSplit.Get().text
	})
	showSwarmCTA := ui.NewMemo(func() bool {
		return hintSplit.Get().showCTA
	})

	hadStream := row.Streaming.Peek()
	useStaticView := ui.NewMemo(func() bool {
		if row.Streaming.Get() {
			hadStream = true
			return false
		}
		if !hadStream {
			return true
		}
		if activeFindQuery(state) != "" {
			return true
		}
		txt := cleanedText.Get()
		if enableOpenUI && containsOpenUIFence(txt) {
			return true
		}
		if hasOversizeMarkdownBlock(txt, DefaultOversizeParagraphBytes) {
			return true
		}
		if strings.Contains(txt, "[!") || strings.Contains(txt, "carousel") {
			return true
		}
		return false
	})

	if !enableOpenUI {
		ui.Show(func() bool { return !useStaticView.Get() }, func() {
			streamOpts := resolveRowOpts(cleanedText.Peek(), true)
			renderScaledMarkdownStream(t, scaleSig, streamOpts, cleanedText, row.Done)
		}, func() {
			ui.Dynamic(func() {
				txt := cleanedText.Get()
				if strings.TrimSpace(txt) == "" {
					return
				}
				scale := DefaultFontScale
				if scaleSig != nil {
					scale = scaleSig.Get()
				}
				findQ := activeFindQuery(state)
				activeFind := findQ != "" && isActiveFindRow(state, row.ID)
				renderStaticMarkdownOnlyFor(t, scale, opts, actions, row.ID, txt, findQ, 1, activeFind)
			})
		})
		ui.Show(showSwarmCTA, func() {
			renderOpenSwarmViewButton(t, scaleSig, actions)
		})
		return
	}
	onOpenUI := func(ev openui.ActionEvent) {
		if actions != nil {
			actions.OpenUIAction(row.ID, ev)
		}
	}
	if state != nil {
		type patchFenceWatchState struct {
			streaming bool
			text      string
		}
		ui.Watch(
			func() patchFenceWatchState {
				if row.Streaming.Get() {
					return patchFenceWatchState{streaming: true}
				}
				return patchFenceWatchState{text: row.Text.Get()}
			},
			func(cur, prev patchFenceWatchState) {
				if cur.streaming {
					state.markPatchFenceLive(row.ID, true)
					return
				}
				wasLive := state.markPatchFenceLive(row.ID, false) || prev.streaming
				if !wasLive || cur.text == "" || !containsOpenUIFence(cur.text) {
					return
				}
				patchSlot := 0
				for _, bseg := range SplitOpenUISegments(cur.text) {
					if bseg.Kind != BodySegmentOpenUIPatch {
						continue
					}
					slot := patchSlot
					patchSlot++
					if !bseg.Closed {
						continue
					}
					state.applyOpenUIPatchFence(row.ID, slot, bseg.TargetID, bseg.Text)
				}
			},
		)
	}
	hasStreamingOpenUI := ui.NewMemo(func() bool {
		return row.Streaming.Get() && containsOpenUIFence(row.Text.Get())
	})

	ui.Show(func() bool { return !useStaticView.Get() }, func() {
		ui.Show(hasStreamingOpenUI, func() {
			streamOpts := resolveRowOpts(row.Text.Peek(), true)
			renderStreamingOpenUISegments(t, state, scaleSig, streamOpts, actions, row, onOpenUI, onBeforeToggle)
		}, func() {
			streamOpts := resolveRowOpts(cleanedText.Peek(), true)
			renderScaledMarkdownStream(t, scaleSig, streamOpts, cleanedText, row.Done)
		})
	}, func() {
		ui.Dynamic(func() {
			txt := cleanedText.Get()
			if strings.TrimSpace(txt) == "" {
				return
			}
			scale := DefaultFontScale
			if scaleSig != nil {
				scale = scaleSig.Get()
			}
			updateMarkdownScale(t, opts, scale)
			renderStaticMessageSegments(t, state, scale, opts, actions, row, txt, onOpenUI, onBeforeToggle)
		})
	})

	ui.Show(showSwarmCTA, func() {
		renderOpenSwarmViewButton(t, scaleSig, actions)
	})

	if row.OpenUISource != nil {
		ui.Dynamic(func() {
			scale := DefaultFontScale
			if scaleSig != nil {
				scale = scaleSig.Get()
			}
			src := strings.TrimSpace(row.OpenUISource.Get())
			if src == "" {
				return
			}
			renderOpenUIDoc(
				scaledChatTokens(t, scale),
				state,
				openui.ParseBatch(chatOpenUILib(), src),
				row,
				-1,
				src,
				onOpenUI,
				onBeforeToggle,
			)
		})
	}
}

func isSwarmBoardHintLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return false
	}
	low := strings.ToLower(trimmed)
	if strings.HasPrefix(low, "[") && strings.Contains(low, "](sidecar://swarm/") && strings.HasSuffix(low, ")") {
		return true
	}
	norm := strings.Trim(low, "*_`~")
	norm = strings.ReplaceAll(norm, "`", "")
	norm = strings.TrimSpace(strings.TrimSuffix(norm, "."))
	if !strings.HasPrefix(norm, "run /swarm board") {
		return false
	}
	rest := strings.TrimSpace(strings.TrimPrefix(norm, "run /swarm board"))
	if strings.HasPrefix(rest, "(") {
		end := strings.IndexByte(rest, ')')
		if end < 0 {
			return false
		}
		rest = strings.TrimSpace(rest[end+1:])
	}
	return rest == "to open the live board" || rest == "to open the swarm board"
}

func extractSwarmBoardHint(raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	low := strings.ToLower(raw)
	if !strings.Contains(low, "/swarm board") && !strings.Contains(low, "sidecar://swarm/") {
		return raw, false
	}
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	out := make([]string, 0, len(lines))
	inFence := false
	var fenceChar byte
	fenceLen := 0
	found := false

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if len(trimmed) >= 3 && (trimmed[0] == '`' || trimmed[0] == '~') {
			ch := trimmed[0]
			n := 0
			for n < len(trimmed) && trimmed[n] == ch {
				n++
			}
			if n >= 3 {
				if !inFence {
					inFence = true
					fenceChar = ch
					fenceLen = n
				} else if ch == fenceChar && n >= fenceLen && strings.TrimSpace(trimmed[n:]) == "" {
					inFence = false
					fenceChar = 0
					fenceLen = 0
				}
			}
		}
		if !inFence && isSwarmBoardHintLine(line) {
			found = true
			continue
		}
		out = append(out, line)
	}
	if !found {
		return raw, false
	}
	cleaned := strings.TrimRight(strings.Join(out, "\n"), " \t\n")
	return cleaned, true
}

func renderOpenSwarmViewButton(t kit.Tokens, scaleSig *ui.Signal[int], actions ChatActions) {
	ui.Dynamic(func() {
		scale := DefaultFontScale
		if scaleSig != nil {
			scale = scaleSig.Get()
		}
		ct := resolveChatTokens(t, scale)
		label := ct.Tokens.T(i18n.KeyChatSwarmOpenSidebarView)
		btn := ui.Row().Role(ui.RoleButton).Label(label).Focusable().Style(
			s.AlignSelf(s.Start),
			s.Align(s.Center),
			s.Gap(6),
			s.Margin(4, 0, 0, 0),
			s.Padding(5, 10),
			s.Radius(ChatRadiusMD),
			s.Background(ct.SubtleFill),
			s.BorderWidth(ct.BorderWidth),
			s.BorderColor(ct.HairlineSubtle),
			s.TextColor(ct.BodyInk),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(ct.HoverBG), s.BorderColor(ct.HairlineStrong), s.TextColor(ct.StrongInk)),
			s.Pressed(s.Scale(0.98)),
			kit.ButtonPressMotion(),
			ct.focusRingAttr(),
		)
		btn.OnClick(func() {
			if actions != nil {
				actions.OpenSwarmPanel()
			}
		})
		btn.Children(func() {
			ui.Box().Style(s.TextColor(ct.LinkInk), s.NoShrink(true)).Children(func() {
				icons.Render(icons.SwarmView, stepRowIconSize(ct)+1)
			})
			ui.Text(label).Style(
				ct.sansStyle(ct.BodySize, s.Medium),
				s.NoWrap(true),
			)
		})
	})
}

func renderDowngradedBlock(t kit.Tokens, scale int, seg declarative.MarkdownSegment) {
	ct := resolveChatTokens(t, scale)
	ui.Column().Style(
		s.Width(s.Fill),
		s.Background(ct.CodeBG),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(ct.HairlineSubtle),
		s.Radius(ChatRadiusMD),
		s.Padding(10, 12),
		s.Gap(6),
	).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(6), s.TextColor(ct.WarnInk)).Children(func() {
			icons.Render(icons.AlertTriangle, 14)
			ui.Text(t.T(i18n.KeyChatPlainTextFallback)).Style(
				ct.sansStyle(ct.CaptionSize, s.Medium),
				s.TextColor(ct.WarnInk),
			)
		})
		ui.Text(seg.Text).Style(
			ct.monoStyle(ct.CodeSize),
			s.TextColor(ct.BodyInk),
			s.Width(s.Fill),
		)
	})
}
