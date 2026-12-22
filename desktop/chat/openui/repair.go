package openui

import (
	"fmt"
	"slices"
	"strings"
)

// RepairOpenUISource repairs common LLM syntax errors in OpenUI Lang source
// text by normalizing curly delimiter quotes, closing stray/unterminated
// quotes, closing trailing unclosed parens/brackets/braces, and collecting
// diagnostic hints for unsupported named-argument syntax (e.g. title="...").
func RepairOpenUISource(src string) (string, []string) {
	if strings.TrimSpace(src) == "" {
		return src, nil
	}
	norm := strings.ReplaceAll(src, "\r\n", "\n")
	if prefix, body, suffix, wrapped := splitOpenUIEnvelope(norm); wrapped {
		fixedBody, hints := repairMaybeFencedBody(body)
		return prefix + fixedBody + suffix, hints
	}
	return repairMaybeFencedBody(norm)
}

func repairMaybeFencedBody(norm string) (string, []string) {
	if prefix, body, suffix, fenced := splitSingleFence(norm); fenced {
		fixedBody, hints := repairOpenUIBody(body)
		return prefix + fixedBody + suffix, hints
	}
	return repairOpenUIBody(norm)
}

func splitSingleFence(norm string) (prefix, body, suffix string, ok bool) {
	if !strings.Contains(norm, "```") {
		return "", "", "", false
	}
	lines := strings.Split(norm, "\n")
	openIdx := -1
	closeIdx := -1
	for i, ln := range lines {
		if _, _, isFence := isFenceLine(ln); isFence {
			if openIdx < 0 {
				openIdx = i
			} else {
				closeIdx = i
				break
			}
		}
	}
	if openIdx < 0 {
		return "", "", "", false
	}
	prefix = strings.Join(lines[:openIdx+1], "\n") + "\n"
	if closeIdx < 0 {
		body = strings.Join(lines[openIdx+1:], "\n")
		return prefix, body, "", true
	}
	body = strings.Join(lines[openIdx+1:closeIdx], "\n")
	suffix = "\n" + strings.Join(lines[closeIdx:], "\n")
	return prefix, body, suffix, true
}

func splitOpenUIEnvelope(norm string) (prefix, body, suffix string, ok bool) {
	if !strings.Contains(norm, "]]>openui:") {
		return "", "", "", false
	}
	lines := strings.Split(norm, "\n")
	contentStart := -1
	for i, ln := range lines {
		if strings.HasPrefix(ln, "]]>openui:content") {
			contentStart = i + 1
		}
	}
	if contentStart < 0 || contentStart > len(lines) {
		return "", "", "", false
	}
	contentEnd := len(lines)
	for i := contentStart; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "]]>openui:") {
			contentEnd = i
			break
		}
	}
	prefix = strings.Join(lines[:contentStart], "\n") + "\n"
	body = strings.Join(lines[contentStart:contentEnd], "\n")
	if contentEnd < len(lines) {
		suffix = "\n" + strings.Join(lines[contentEnd:], "\n")
	}
	return prefix, body, suffix, true
}

func repairOpenUIBody(norm string) (string, []string) {
	var hints []string
	cur, curlyCount := normalizeCurlyQuotes(norm)
	if curlyCount > 0 {
		hints = append(hints, fmt.Sprintf("normalized %d curly quote(s) to ASCII quotes", curlyCount))
	}
	cur, quoteHints := fixStrayAndUnclosedQuotes(cur)
	hints = append(hints, quoteHints...)
	cur, delimHints := closeDanglingDelimiters(cur)
	hints = append(hints, delimHints...)
	namedHints := detectNamedArgumentHints(cur, DefaultNeoWarpLibrary())
	hints = append(hints, namedHints...)
	return cur, hints
}

func normalizeCurlyQuotes(src string) (string, int) {
	if !strings.ContainsAny(src, "\u201c\u201d\u2018\u2019") {
		return src, 0
	}
	var b strings.Builder
	b.Grow(len(src))
	var quote byte
	esc := false
	replaced := 0
	for _, r := range src {
		if quote != 0 {
			b.WriteRune(r)
			if esc {
				esc = false
				continue
			}
			if r == '\\' {
				esc = true
				continue
			}
			if r == rune(quote) {
				quote = 0
			}
			continue
		}
		switch r {
		case '"', '\'':
			quote = byte(r)
			b.WriteRune(r)
		case '\u201c', '\u201d':
			b.WriteByte('"')
			replaced++
		case '\u2018', '\u2019':
			b.WriteByte('\'')
			replaced++
		default:
			b.WriteRune(r)
		}
	}
	return b.String(), replaced
}

func fixStrayAndUnclosedQuotes(src string) (string, []string) {
	lines := strings.Split(src, "\n")
	var hints []string
	var quote byte
	esc := false
	var stack []byte

	for idx, ln := range lines {
		lineQuoteStart := quote
		for i := 0; i < len(ln); i++ {
			ch := ln[i]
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
			if ch == '#' || (ch == '/' && i+1 < len(ln) && ln[i+1] == '/') {
				break
			}
			if ch == '"' || ch == '\'' {
				quote = ch
				continue
			}
			switch ch {
			case '(', '[', '{':
				stack = append(stack, ch)
			case ')', ']', '}':
				if len(stack) > 0 && matchingClose(stack[len(stack)-1]) == ch {
					stack = stack[:len(stack)-1]
				}
			}
		}
		esc = false

		if quote == 0 {
			continue
		}
		nextIsStmt := idx+1 >= len(lines) || isStatementStartLine(lines[idx+1])
		if !nextIsStmt {
			continue
		}
		trimmedRight := strings.TrimRight(ln, " \t")
		if lineQuoteStart == 0 && len(trimmedRight) > 0 && trimmedRight[len(trimmedRight)-1] == quote {
			prefix := strings.TrimRight(trimmedRight[:len(trimmedRight)-1], " \t")
			if len(prefix) > 0 {
				last := prefix[len(prefix)-1]
				if last == ')' || last == ']' || last == '}' {
					lines[idx] = prefix
					quote = 0
					hints = append(hints, fmt.Sprintf("line %d: removed stray trailing quote", idx+1))
					continue
				}
			}
		}
		tailClosers := countMatchingTrailingClosers(trimmedRight, stack)
		if tailClosers > 0 {
			splitAt := len(trimmedRight) - tailClosers
			lines[idx] = trimmedRight[:splitAt] + string(quote) + trimmedRight[splitAt:]
			stack = stack[:len(stack)-tailClosers]
		} else {
			lines[idx] = ln + string(quote)
		}
		quote = 0
		hints = append(hints, fmt.Sprintf("line %d: closed unterminated string literal", idx+1))
	}
	return strings.Join(lines, "\n"), hints
}

func countMatchingTrailingClosers(line string, openStack []byte) int {
	if len(openStack) == 0 || len(line) == 0 {
		return 0
	}
	matched := 0
	pos := len(line) - 1
	top := len(openStack) - 1
	for pos >= 0 && top >= 0 {
		ch := line[pos]
		if ch != ')' && ch != ']' && ch != '}' {
			break
		}
		if matchingClose(openStack[top]) != ch {
			break
		}
		matched++
		pos--
		top--
	}
	return matched
}

func closeDanglingDelimiters(src string) (string, []string) {
	var quote byte
	esc := false
	var stack []byte
	for i := 0; i < len(src); i++ {
		ch := src[i]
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
		if ch == '#' || (ch == '/' && i+1 < len(src) && src[i+1] == '/') {
			for i < len(src) && src[i] != '\n' {
				i++
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			quote = ch
			continue
		}
		switch ch {
		case '(', '[', '{':
			stack = append(stack, ch)
		case ')', ']', '}':
			if len(stack) > 0 && matchingClose(stack[len(stack)-1]) == ch {
				stack = stack[:len(stack)-1]
			}
		}
	}
	if len(stack) == 0 {
		return src, nil
	}
	trimmed := strings.TrimRight(src, " \t\r\n")
	trimmed = strings.TrimRight(trimmed, ",")
	var closers strings.Builder
	for i := len(stack) - 1; i >= 0; i-- {
		closers.WriteByte(matchingClose(stack[i]))
	}
	closing := closers.String()
	hint := fmt.Sprintf("closed %d unclosed delimiter(s): %s", len(closing), closing)
	return trimmed + closing, []string{hint}
}

type callFrame struct {
	delim byte
	name  string
}

func detectNamedArgumentHints(src string, lib *LibrarySpec) []string {
	var hints []string
	seen := make(map[string]bool)
	var frames []callFrame
	var quote byte
	esc := false
	lastWord := ""
	n := len(src)

	for i := 0; i < n; {
		ch := src[i]
		if quote != 0 {
			if esc {
				esc = false
			} else if ch == '\\' {
				esc = true
			} else if ch == quote {
				quote = 0
			}
			i++
			continue
		}
		if ch == '#' || (ch == '/' && i+1 < n && src[i+1] == '/') {
			for i < n && src[i] != '\n' {
				i++
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			quote = ch
			lastWord = ""
			i++
			continue
		}
		if ch == '$' && i+1 < n && isIdentStart(src[i+1]) {
			i = scanIdentEnd(src, i+2)
			lastWord = ""
			continue
		}
		if ch == '@' && i+1 < n && isIdentStart(src[i+1]) {
			end := scanIdentEnd(src, i+2)
			lastWord = "@" + src[i+1:end]
			i = end
			continue
		}
		if isIdentStart(ch) {
			end := scanIdentEnd(src, i+1)
			word := src[i:end]
			j := end
			for j < n && (src[j] == ' ' || src[j] == '\t') {
				j++
			}
			inCall := len(frames) > 0 && frames[len(frames)-1].delim == '('
			if inCall && j < n && src[j] == '=' && (j+1 >= n || src[j+1] != '=') {
				prevIsBangOrCmp := j > 0 && (src[j-1] == '!' || src[j-1] == '<' || src[j-1] == '>')
				if !prevIsBangOrCmp {
					callName := frames[len(frames)-1].name
					key := callName + ":" + word
					if !seen[key] {
						seen[key] = true
						hints = append(hints, formatNamedArgHint(callName, word, lib))
					}
				}
			}
			lastWord = word
			i = end
			continue
		}
		switch ch {
		case '(':
			frames = append(frames, callFrame{delim: '(', name: lastWord})
			lastWord = ""
		case '[', '{':
			frames = append(frames, callFrame{delim: ch})
			lastWord = ""
		case ')', ']', '}':
			if len(frames) > 0 && matchingClose(frames[len(frames)-1].delim) == ch {
				frames = frames[:len(frames)-1]
			}
			lastWord = ""
		case ' ', '\t', '\r', '\n':
		default:
			lastWord = ""
		}
		i++
	}
	return hints
}

func formatNamedArgHint(callName, argName string, lib *LibrarySpec) string {
	target := "call"
	if callName != "" {
		target = callName + "(...)"
	}
	hint := fmt.Sprintf("named argument %q in %s is unsupported; OpenUI uses positional arguments", argName+"=", target)
	if lib != nil && callName != "" {
		if spec, ok := lib.LookupComponent(callName); ok && len(spec.Props) > 0 {
			names := make([]string, len(spec.Props))
			for i, p := range spec.Props {
				if p.Required {
					names[i] = p.Name + "*"
				} else {
					names[i] = p.Name
				}
			}
			hint += fmt.Sprintf(" (expected: %s(%s))", spec.Name, strings.Join(names, ", "))
		}
	}
	return hint
}

// SettleStreamingValue withholds potentially incomplete trailing numeric or
// array values while streaming to prevent visual flicker and number jitter.
// When streaming is false, v is returned unchanged.
func SettleStreamingValue(v any, streaming bool) any {
	if !streaming || v == nil {
		return v
	}
	switch x := v.(type) {
	case float64, int, int64:
		return nil
	case string:
		if isIncompleteStreamingNumberText(x) {
			return nil
		}
		return x
	case []any:
		if len(x) == 0 {
			return []any{}
		}
		if isRowSlice(x) {
			return SettleStreamingRows(x, true)
		}
		return slices.Clone(x[:len(x)-1])
	default:
		return v
	}
}

func isIncompleteStreamingNumberText(s string) bool {
	t := strings.TrimSpace(s)
	if t == "" {
		return false
	}
	switch t {
	case "-", "+", ".", "-.", "+.", "$":
		return true
	}
	last := t[len(t)-1]
	if last == '.' || last == 'e' || last == 'E' {
		return hasLeadingNumericPrefix(t[:len(t)-1])
	}
	if (last == '+' || last == '-') && len(t) >= 2 {
		prev := t[len(t)-2]
		if prev == 'e' || prev == 'E' {
			return hasLeadingNumericPrefix(t[:len(t)-2])
		}
	}
	return false
}

func hasLeadingNumericPrefix(prefix string) bool {
	if prefix == "" {
		return false
	}
	i := 0
	if prefix[0] == '-' || prefix[0] == '+' || prefix[0] == '$' {
		i++
	}
	hasDigit := false
	for ; i < len(prefix); i++ {
		ch := prefix[i]
		if ch >= '0' && ch <= '9' {
			hasDigit = true
			continue
		}
		if ch != '.' && ch != ',' {
			return false
		}
	}
	return hasDigit
}

func isRowSlice(arr []any) bool {
	for _, el := range arr {
		if el == nil {
			continue
		}
		switch el.(type) {
		case map[string]any, []any:
			return true
		default:
			return false
		}
	}
	return false
}

// SettleStreamingRows withholds the trailing potentially incomplete row while
// streaming so tables and charts only render settled rows without jitter.
// When streaming is false, rows is returned unchanged.
func SettleStreamingRows(rows []any, streaming bool) []any {
	if !streaming {
		return rows
	}
	if len(rows) <= 1 {
		return []any{}
	}
	end := len(rows) - 1
	for end > 0 && rows[end-1] == nil {
		end--
	}
	if end <= 0 {
		return []any{}
	}
	return slices.Clone(rows[:end])
}
