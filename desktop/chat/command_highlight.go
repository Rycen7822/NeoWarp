package chat

import (
	"encoding/json"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/syntax"
)

const (
	maxHighlightedOutputLines = 500
	maxHighlightedOutputBytes = 64 * 1024
)

type commandHighlightPalette struct {
	cc          *markdown.CodeColors
	bg          theme.RGBA
	prompt      s.Color
	promptAttr  s.Attr
	cmd         s.Color
	keyword     s.Color
	keywordAttr s.Attr
	flag        s.Color
	str         s.Color
	varCol      s.Color
	op          s.Color
	num         s.Color
	comment     s.Color
	commentAttr s.Attr
	arg         s.Color
	warn        s.Color
	warnAttr    s.Attr
	success     s.Color
	successAttr s.Attr
	errCol      s.Color
	errAttr     s.Attr
	link        s.Color
	hint        s.Color
	muted       s.Color
	ansi16      [16]s.Color
}

func resolveCommandHighlightPalette(ct chatTokens) commandHighlightPalette {
	cc := buildChatCodeColorsFromTokens(ct)
	p := ct.Tokens.Palette
	bg := chatRGBA(ct.CodeBG.R, ct.CodeBG.G, ct.CodeBG.B)
	if ct.IsLight && p.Surface1.A > 0 {
		bg = p.Surface1.Solid()
	}
	contrast := func(raw theme.RGBA) s.Color {
		return kit.Color(theme.ForegroundColorWithMinimumContrast(raw, bg, theme.MinContrastText))
	}
	warnRaw := p.StatusWarning
	if warnRaw.A == 0 {
		warnRaw = p.Raw.ANSI.Normal.Yellow
	}
	rawANSI := p.Raw.ANSI.Array()
	var ansi16 [16]s.Color
	for i, c := range rawANSI {
		ansi16[i] = contrast(c)
	}
	pickToken := func(kind syntax.TokenKind, fallback s.Color) s.Color {
		if c := cc.Tokens[kind].Color; c.IsSet() {
			return c
		}
		return fallback
	}
	kwCol := pickToken(syntax.TokenKeyword, ct.LinkInk)
	cmtCol := pickToken(syntax.TokenComment, ct.HintInk)
	warnCol := contrast(warnRaw)
	return commandHighlightPalette{
		cc:          cc,
		bg:          bg,
		prompt:      ct.LinkInk,
		promptAttr:  s.Of(s.TextColor(ct.LinkInk), s.FontWeight(s.Semibold)),
		cmd:         pickToken(syntax.TokenFunction, ct.StrongInk),
		keyword:     kwCol,
		keywordAttr: s.Of(s.TextColor(kwCol), s.FontWeight(s.Medium)),
		flag:        pickToken(syntax.TokenAttribute, ct.LinkInk),
		str:         pickToken(syntax.TokenString, ct.BodyInk),
		varCol:      pickToken(syntax.TokenProperty, ct.LinkInk),
		op:          pickToken(syntax.TokenTag, ct.MutedInk),
		num:         pickToken(syntax.TokenNumber, ct.SuccessInk),
		comment:     cmtCol,
		commentAttr: s.Of(s.TextColor(cmtCol), s.Italic(true)),
		arg:         ct.StrongInk,
		warn:        warnCol,
		warnAttr:    s.Of(s.TextColor(warnCol), s.FontWeight(s.Semibold)),
		success:     ct.SuccessInk,
		successAttr: s.Of(s.TextColor(ct.SuccessInk), s.FontWeight(s.Semibold)),
		errCol:      ct.ErrorInk,
		errAttr:     s.Of(s.TextColor(ct.ErrorInk), s.FontWeight(s.Semibold)),
		link:        ct.LinkInk,
		hint:        ct.HintInk,
		muted:       ct.MutedInk,
		ansi16:      ansi16,
	}
}

var shellKeywords = map[string]bool{
	"if": true, "then": true, "else": true, "elif": true, "fi": true,
	"case": true, "esac": true, "for": true, "select": true, "while": true,
	"until": true, "do": true, "done": true, "in": true, "function": true,
	"export": true, "local": true, "declare": true, "readonly": true,
	"unset": true, "shift": true, "source": true, "alias": true, "eval": true,
	"return": true, "exit": true, "break": true, "continue": true, "set": true,
	"trap": true, "foreach": true, "try": true, "catch": true, "finally": true,
	"param": true, "switch": true, "throw": true,
}

var shellCommandWrappers = map[string]bool{
	"sudo": true, "env": true, "time": true, "exec": true, "nohup": true,
	"command": true, "builtin": true, "xargs": true, "watch": true, "wsl": true,
}

func appendMergedSpan(out []ui.Span, text string, style s.Attr) []ui.Span {
	if text == "" {
		return out
	}
	if n := len(out); n > 0 && out[n-1].Style == style {
		out[n-1].Text += text
		return out
	}
	return append(out, ui.Span{Text: text, Style: style})
}

func isShellWordBreak(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '|', '&', ';', '(', ')', '<', '>', '"', '\'', '`', '#':
		return true
	}
	return false
}

func isShellIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isShellIdentPart(b byte) bool {
	return isShellIdentStart(b) || (b >= '0' && b <= '9')
}

func isNumberToken(tok string) bool {
	if tok == "" {
		return false
	}
	hasDigit := false
	dotSeen := false
	start := 0
	if strings.HasPrefix(tok, "0x") || strings.HasPrefix(tok, "0X") {
		if len(tok) == 2 {
			return false
		}
		for i := 2; i < len(tok); i++ {
			c := tok[i]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				return false
			}
		}
		return true
	}
	for i := start; i < len(tok); i++ {
		c := tok[i]
		if c >= '0' && c <= '9' {
			hasDigit = true
		} else if c == '.' && !dotSeen {
			dotSeen = true
		} else {
			return false
		}
	}
	return hasDigit
}

func scanShellVarEnd(src string, i int) int {
	n := len(src)
	if i+1 >= n {
		return i + 1
	}
	next := src[i+1]
	if next == '{' {
		j := i + 2
		for j < n && src[j] != '}' && src[j] != '\n' {
			j++
		}
		if j < n && src[j] == '}' {
			return j + 1
		}
		return j
	}
	if next == '?' || next == '$' || next == '!' || next == '@' || next == '*' || next == '#' || (next >= '0' && next <= '9') {
		return i + 2
	}
	if isShellIdentStart(next) {
		j := i + 2
		for j < n && (isShellIdentPart(src[j]) || src[j] == ':') {
			j++
		}
		return j
	}
	return i + 1
}

func scanShellOperator(src string, i int) (end int, resetsCmd bool) {
	n := len(src)
	b := src[i]
	if (b >= '0' && b <= '9') && i+1 < n && (src[i+1] == '>' || src[i+1] == '<') {
		j := i + 2
		if j < n && (src[j] == '>' || src[j] == '&') {
			j++
			if j < n && src[j-1] == '&' && (src[j] >= '0' && src[j] <= '9' || src[j] == '-') {
				j++
			}
		}
		return j, false
	}
	switch b {
	case '|':
		if i+1 < n && (src[i+1] == '|' || src[i+1] == '&') {
			return i + 2, true
		}
		return i + 1, true
	case '&':
		if i+1 < n && (src[i+1] == '&' || src[i+1] == '>') {
			return i + 2, src[i+1] == '&'
		}
		return i + 1, true
	case ';':
		if i+1 < n && src[i+1] == ';' {
			return i + 2, true
		}
		return i + 1, true
	case '(':
		return i + 1, true
	case ')':
		return i + 1, false
	case '>':
		if i+1 < n && (src[i+1] == '>' || src[i+1] == '&') {
			j := i + 2
			if j < n && src[j-1] == '&' && (src[j] >= '0' && src[j] <= '9' || src[j] == '-') {
				j++
			}
			return j, false
		}
		return i + 1, false
	case '<':
		if i+2 < n && src[i+1] == '<' && src[i+2] == '<' {
			return i + 3, false
		}
		if i+1 < n && (src[i+1] == '<' || src[i+1] == '&' || src[i+1] == '>') {
			return i + 2, false
		}
		return i + 1, false
	}
	return i, false
}

func highlightShellCommandSpans(ct chatTokens, cmd string, withPrompt bool) []ui.Span {
	pal := resolveCommandHighlightPalette(ct)
	out := make([]ui.Span, 0, 16)
	if withPrompt {
		out = appendMergedSpan(out, "$ ", pal.promptAttr)
	}
	n := len(cmd)
	expectCmd := true
	inAssignVal := false
	i := 0
	for i < n {
		b := cmd[i]
		if b == ' ' || b == '\t' || b == '\r' || b == '\n' {
			j := i + 1
			for j < n && (cmd[j] == ' ' || cmd[j] == '\t' || cmd[j] == '\r' || cmd[j] == '\n') {
				if cmd[j] == '\n' {
					expectCmd = true
				}
				j++
			}
			if b == '\n' {
				expectCmd = true
			}
			inAssignVal = false
			out = appendMergedSpan(out, cmd[i:j], s.TextColor(pal.arg))
			i = j
			continue
		}
		if b == '#' && (i == 0 || cmd[i-1] == ' ' || cmd[i-1] == '\t' || cmd[i-1] == '\n' || cmd[i-1] == ';') {
			j := i + 1
			for j < n && cmd[j] != '\n' {
				j++
			}
			out = appendMergedSpan(out, cmd[i:j], pal.commentAttr)
			i = j
			continue
		}
		if b == '\'' {
			j := i + 1
			for j < n && cmd[j] != '\'' {
				j++
			}
			if j < n {
				j++
			}
			out = appendMergedSpan(out, cmd[i:j], s.TextColor(pal.str))
			if !inAssignVal {
				expectCmd = false
			}
			i = j
			continue
		}
		if b == '"' {
			out = appendMergedSpan(out, "\"", s.TextColor(pal.str))
			j := i + 1
			segStart := j
			for j < n && cmd[j] != '"' {
				if cmd[j] == '\\' && j+1 < n {
					j += 2
					continue
				}
				if cmd[j] == '$' && j+1 < n && cmd[j+1] != '"' && cmd[j+1] != ' ' {
					if j > segStart {
						out = appendMergedSpan(out, cmd[segStart:j], s.TextColor(pal.str))
					}
					vEnd := scanShellVarEnd(cmd, j)
					if vEnd > j+1 {
						out = appendMergedSpan(out, cmd[j:vEnd], s.TextColor(pal.varCol))
						j = vEnd
						segStart = j
						continue
					}
				}
				j++
			}
			if j > segStart {
				out = appendMergedSpan(out, cmd[segStart:j], s.TextColor(pal.str))
			}
			if j < n && cmd[j] == '"' {
				out = appendMergedSpan(out, "\"", s.TextColor(pal.str))
				j++
			}
			if !inAssignVal {
				expectCmd = false
			}
			i = j
			continue
		}
		if b == '`' {
			j := i + 1
			for j < n && cmd[j] != '`' {
				if cmd[j] == '\\' && j+1 < n {
					j += 2
					continue
				}
				j++
			}
			if j < n {
				j++
			}
			out = appendMergedSpan(out, cmd[i:j], s.TextColor(pal.str))
			if !inAssignVal {
				expectCmd = false
			}
			i = j
			continue
		}
		if b == '$' && i+1 < n && cmd[i+1] == '(' {
			out = appendMergedSpan(out, "$(", s.TextColor(pal.op))
			expectCmd = true
			inAssignVal = false
			i += 2
			continue
		}
		if b == '$' {
			vEnd := scanShellVarEnd(cmd, i)
			if vEnd > i+1 {
				out = appendMergedSpan(out, cmd[i:vEnd], s.TextColor(pal.varCol))
				if !inAssignVal {
					expectCmd = false
				}
				i = vEnd
				continue
			}
		}
		if opEnd, resets := scanShellOperator(cmd, i); opEnd > i {
			out = appendMergedSpan(out, cmd[i:opEnd], s.TextColor(pal.op))
			inAssignVal = false
			if resets {
				expectCmd = true
			}
			i = opEnd
			continue
		}
		j := i
		for j < n && !isShellWordBreak(cmd[j]) {
			if cmd[j] == '\\' && j+1 < n {
				j += 2
				continue
			}
			if cmd[j] == '$' && j > i {
				break
			}
			j++
		}
		if j == i {
			out = appendMergedSpan(out, cmd[i:i+1], s.TextColor(pal.arg))
			i++
			continue
		}
		tok := cmd[i:j]
		if expectCmd && !inAssignVal {
			if eq := strings.IndexByte(tok, '='); eq > 0 && isShellIdentStart(tok[0]) {
				validName := true
				for k := 1; k < eq; k++ {
					if !isShellIdentPart(tok[k]) {
						validName = false
						break
					}
				}
				if validName {
					out = appendMergedSpan(out, tok[:eq], s.TextColor(pal.varCol))
					out = appendMergedSpan(out, "=", s.TextColor(pal.op))
					inAssignVal = true
					i += eq + 1
					continue
				}
			}
			low := strings.ToLower(tok)
			switch {
			case shellKeywords[low]:
				out = appendMergedSpan(out, tok, pal.keywordAttr)
				if low == "then" || low == "else" || low == "do" || low == "elif" {
					expectCmd = true
				} else {
					expectCmd = false
				}
			case shellCommandWrappers[low]:
				out = appendMergedSpan(out, tok, s.TextColor(pal.cmd))
				expectCmd = true
			default:
				out = appendMergedSpan(out, tok, s.TextColor(pal.cmd))
				expectCmd = false
			}
		} else {
			low := strings.ToLower(tok)
			switch {
			case shellKeywords[low] && (low == "in" || low == "then" || low == "do" || low == "done" || low == "fi" || low == "esac"):
				out = appendMergedSpan(out, tok, pal.keywordAttr)
				expectCmd = low == "then" || low == "do"
			case len(tok) > 1 && tok[0] == '-':
				if eq := strings.IndexByte(tok, '='); eq > 1 {
					out = appendMergedSpan(out, tok[:eq], s.TextColor(pal.flag))
					out = appendMergedSpan(out, "=", s.TextColor(pal.op))
					i += eq + 1
					continue
				}
				out = appendMergedSpan(out, tok, s.TextColor(pal.flag))
			case isNumberToken(tok):
				out = appendMergedSpan(out, tok, s.TextColor(pal.num))
			default:
				out = appendMergedSpan(out, tok, s.TextColor(pal.arg))
			}
		}
		i = j
	}
	if len(out) == 0 {
		out = append(out, ui.Span{Text: " ", Style: s.TextColor(pal.arg)})
	}
	return out
}

func isUnsafeControlRune(r rune) bool {
	if r == '\n' || r == '\t' {
		return false
	}
	if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
		return true
	}
	return (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069)
}

func sanitizeOutputLineKeepSGR(line string) string {
	var b strings.Builder
	b.Grow(len(line))
	i := 0
	for i < len(line) {
		if line[i] == 0x1b {
			if i+1 >= len(line) {
				i++
				continue
			}
			next := line[i+1]
			switch next {
			case '[':
				j := i + 2
				for j < len(line) && (line[j] < 0x40 || line[j] > 0x7e) {
					j++
				}
				if j < len(line) {
					if line[j] == 'm' {
						b.WriteString(line[i : j+1])
					}
					i = j + 1
					continue
				}
				i = j
				continue
			case ']':
				j := i + 2
				for j < len(line) {
					if line[j] == 0x07 {
						j++
						break
					}
					if line[j] == 0x1b && j+1 < len(line) && line[j+1] == '\\' {
						j += 2
						break
					}
					j++
				}
				i = j
				continue
			case 'P', '^', '_', 'X':
				j := i + 2
				for j < len(line) {
					if line[j] == 0x1b && j+1 < len(line) && line[j+1] == '\\' {
						j += 2
						break
					}
					j++
				}
				i = j
				continue
			default:
				i += 2
				continue
			}
		}
		r, sz := utf8.DecodeRuneInString(line[i:])
		if !isUnsafeControlRune(r) {
			b.WriteString(line[i : i+sz])
		}
		i += sz
	}
	return b.String()
}

type ansiSGRState struct {
	fg        s.Color
	bg        s.Color
	bold      bool
	dim       bool
	italic    bool
	underline bool
}

func (st ansiSGRState) toAttr(base s.Color) s.Attr {
	fg := st.fg
	if !fg.IsSet() {
		fg = base
	}
	if st.dim {
		fg = fg.Alpha(0.72)
	}
	attr := s.TextColor(fg)
	if st.bg.IsSet() {
		attr = s.Of(attr, s.Background(st.bg))
	}
	if st.bold {
		attr = s.Of(attr, s.FontWeight(s.Semibold))
	}
	if st.italic {
		attr = s.Of(attr, s.Italic(true))
	}
	if st.underline {
		attr = s.Of(attr, s.Underline(true))
	}
	return attr
}

func xterm256RGBA(idx int) theme.RGBA {
	if idx >= 16 && idx <= 231 {
		v := idx - 16
		r := v / 36
		g := (v / 6) % 6
		b := v % 6
		level := func(c int) uint8 {
			if c == 0 {
				return 0
			}
			return uint8(55 + c*40)
		}
		return chatRGBA(level(r), level(g), level(b))
	}
	if idx >= 232 && idx <= 255 {
		g := uint8(8 + (idx-232)*10)
		return chatRGBA(g, g, g)
	}
	return theme.RGBA{}
}

func applySGRParams(st *ansiSGRState, params []int, pal commandHighlightPalette) {
	if len(params) == 0 {
		*st = ansiSGRState{}
		return
	}
	legibleFG := func(raw theme.RGBA) s.Color {
		return kit.Color(theme.ForegroundColorWithMinimumContrast(raw, pal.bg, theme.MinContrastText))
	}
	for i := 0; i < len(params); i++ {
		code := params[i]
		switch {
		case code == 0:
			*st = ansiSGRState{}
		case code == 1:
			st.bold = true
		case code == 2:
			st.dim = true
		case code == 3:
			st.italic = true
		case code == 4:
			st.underline = true
		case code == 22:
			st.bold = false
			st.dim = false
		case code == 23:
			st.italic = false
		case code == 24:
			st.underline = false
		case code >= 30 && code <= 37:
			st.fg = pal.ansi16[code-30]
		case code == 39:
			st.fg = s.Color{}
		case code >= 90 && code <= 97:
			st.fg = pal.ansi16[8+code-90]
		case code >= 40 && code <= 47:
			st.bg = pal.ansi16[code-40].Alpha(0.24)
		case code == 49:
			st.bg = s.Color{}
		case code >= 100 && code <= 107:
			st.bg = pal.ansi16[8+code-100].Alpha(0.24)
		case code == 38 || code == 48:
			isFG := code == 38
			if i+2 < len(params) && params[i+1] == 5 {
				idx := params[i+2]
				i += 2
				var col s.Color
				if idx >= 0 && idx < 16 {
					col = pal.ansi16[idx]
				} else if idx >= 16 && idx <= 255 {
					raw := xterm256RGBA(idx)
					if isFG {
						col = legibleFG(raw)
					} else {
						col = kit.Color(raw).Alpha(0.24)
					}
				}
				if isFG {
					st.fg = col
				} else if col.IsSet() {
					st.bg = col.Alpha(0.24)
				}
			} else if i+4 < len(params) && params[i+1] == 2 {
				r := uint8(min(max(params[i+2], 0), 255))
				g := uint8(min(max(params[i+3], 0), 255))
				b := uint8(min(max(params[i+4], 0), 255))
				i += 4
				raw := chatRGBA(r, g, b)
				if isFG {
					st.fg = legibleFG(raw)
				} else {
					st.bg = kit.Color(raw).Alpha(0.24)
				}
			}
		}
	}
}

func parseANSISGRLine(line string, st ansiSGRState, pal commandHighlightPalette, base s.Color) ([]ui.Span, ansiSGRState) {
	clean := sanitizeOutputLineKeepSGR(line)
	out := make([]ui.Span, 0, 8)
	i := 0
	segStart := 0
	for i < len(clean) {
		if clean[i] == 0x1b && i+1 < len(clean) && clean[i+1] == '[' {
			if i > segStart {
				out = appendMergedSpan(out, clean[segStart:i], st.toAttr(base))
			}
			j := i + 2
			for j < len(clean) && clean[j] != 'm' {
				j++
			}
			if j < len(clean) && clean[j] == 'm' {
				paramStr := clean[i+2 : j]
				var params []int
				if paramStr != "" {
					parts := strings.Split(paramStr, ";")
					params = make([]int, 0, len(parts))
					for _, part := range parts {
						if part == "" {
							params = append(params, 0)
						} else if v, err := strconv.Atoi(part); err == nil {
							params = append(params, v)
						}
					}
				}
				applySGRParams(&st, params, pal)
				i = j + 1
				segStart = i
				continue
			}
		}
		i++
	}
	if segStart < len(clean) {
		out = appendMergedSpan(out, clean[segStart:], st.toAttr(base))
	}
	return out, st
}

type toolOutputMode int

const (
	toolOutputPlain toolOutputMode = iota
	toolOutputANSI
	toolOutputDiff
	toolOutputJSON
)

func detectToolOutputMode(text string) toolOutputMode {
	if strings.Contains(text, "\x1b[") {
		return toolOutputANSI
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return toolOutputPlain
	}
	hasMinusHeader := false
	hasPlusHeader := false
	checked := 0
	for _, line := range strings.Split(trimmed, "\n") {
		if checked >= 14 {
			break
		}
		checked++
		if strings.HasPrefix(line, "diff --git ") ||
			(strings.HasPrefix(line, "@@ -") && strings.Contains(line, " @@")) {
			return toolOutputDiff
		}
		if strings.HasPrefix(line, "--- ") {
			hasMinusHeader = true
		} else if strings.HasPrefix(line, "+++ ") {
			hasPlusHeader = true
		}
		if hasMinusHeader && hasPlusHeader {
			return toolOutputDiff
		}
	}
	first := trimmed[0]
	if (first == '{' || first == '[') && len(trimmed) <= 32*1024 && json.Valid([]byte(trimmed)) {
		return toolOutputJSON
	}
	if first == '{' || first == '[' {
		if nl := strings.IndexByte(trimmed, '\n'); nl > 0 {
			firstLine := strings.TrimSpace(trimmed[:nl])
			if (strings.HasPrefix(firstLine, "{") && strings.HasSuffix(firstLine, "}")) ||
				(strings.HasPrefix(firstLine, "[") && strings.HasSuffix(firstLine, "]")) {
				if json.Valid([]byte(firstLine)) {
					return toolOutputJSON
				}
			}
		}
	}
	return toolOutputPlain
}

func tokenizeSyntaxLine(tok syntax.Tokenizer, cc *markdown.CodeColors, line string, inState uint64, base s.Color) ([]ui.Span, uint64) {
	toks, outState := tok.Tokenize(line, inState, nil)
	out := make([]ui.Span, 0, len(toks)+1)
	start := 0
	for _, tk := range toks {
		end := min(tk.End, len(line))
		if end > start {
			col := cc.Tokens[tk.Kind].Color
			if !col.IsSet() {
				col = base
			}
			st := s.TextColor(col)
			if cc.Tokens[tk.Kind].Bold {
				st = s.Of(st, s.FontWeight(s.Semibold))
			} else if cc.Tokens[tk.Kind].Italic {
				st = s.Of(st, s.Italic(true))
			}
			out = appendMergedSpan(out, line[start:end], st)
		}
		start = max(start, end)
	}
	if start < len(line) {
		out = appendMergedSpan(out, line[start:], s.TextColor(base))
	}
	return out, outState
}

func findPathLinePrefixEnd(line string) int {
	n := len(line)
	if n < 5 {
		return 0
	}
	start := 0
	for start < n && (line[start] == ' ' || line[start] == '\t') {
		start++
	}
	if start >= n {
		return 0
	}
	j := start
	if j+2 < n && isASCIIAlphaByte(line[j]) && line[j+1] == ':' && (line[j+2] == '\\' || line[j+2] == '/') {
		j += 3
	}
	hasDotOrSlash := false
	colon1 := -1
	for j < n {
		c := line[j]
		if c == ' ' || c == '\t' || c == '"' || c == '\'' {
			return 0
		}
		if c == '/' || c == '\\' || c == '.' {
			hasDotOrSlash = true
		}
		if c == ':' {
			colon1 = j
			break
		}
		j++
	}
	if !hasDotOrSlash || colon1 <= start+1 || colon1+1 >= n {
		return 0
	}
	k := colon1 + 1
	if line[k] < '0' || line[k] > '9' {
		return 0
	}
	for k < n && line[k] >= '0' && line[k] <= '9' {
		k++
	}
	if k < n && line[k] == ':' && k+1 < n && line[k+1] >= '0' && line[k+1] <= '9' {
		k++
		for k < n && line[k] >= '0' && line[k] <= '9' {
			k++
		}
	}
	if k < n && line[k] == ':' {
		k++
	}
	if k < n && line[k] != ' ' && line[k] != '\t' {
		return 0
	}
	return k
}

func isASCIIAlphaByte(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

func isWordBoundary(line string, start, end int) bool {
	if start > 0 {
		r, _ := utf8.DecodeLastRuneInString(line[:start])
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			return false
		}
	}
	if end < len(line) {
		r, _ := utf8.DecodeRuneInString(line[end:])
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			return false
		}
	}
	return true
}

func highlightSemanticOutputLine(line string, pal commandHighlightPalette, base s.Color) []ui.Span {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return nil
	}
	if strings.HasPrefix(trimmed, "[then_run:") {
		if closeIdx := strings.IndexByte(line, ']'); closeIdx > 0 {
			out := appendMergedSpan(nil, line[:closeIdx+1], s.TextColor(pal.hint))
			if closeIdx+1 < len(line) {
				out = appendMergedSpan(out, line[closeIdx+1:], s.TextColor(base))
			}
			return out
		}
	}
	if strings.HasPrefix(trimmed, "--- PASS:") || strings.HasPrefix(trimmed, "ok  \t") || strings.HasPrefix(trimmed, "PASS") && len(trimmed) <= 6 {
		return []ui.Span{{Text: line, Style: s.TextColor(pal.success)}}
	}
	if strings.HasPrefix(trimmed, "--- FAIL:") || strings.HasPrefix(trimmed, "FAIL\t") ||
		strings.HasPrefix(trimmed, "FAIL") && len(trimmed) <= 6 ||
		strings.HasPrefix(trimmed, "panic:") || strings.HasPrefix(trimmed, "Traceback (most recent call last):") ||
		strings.HasPrefix(trimmed, "exit status ") && trimmed != "exit status 0" {
		return []ui.Span{{Text: line, Style: s.TextColor(pal.errCol)}}
	}
	if strings.HasPrefix(trimmed, "--- SKIP:") || strings.HasPrefix(trimmed, "WARN:") || strings.HasPrefix(trimmed, "WARNING:") {
		return []ui.Span{{Text: line, Style: s.TextColor(pal.warn)}}
	}

	out := make([]ui.Span, 0, 6)
	cursor := 0
	if locEnd := findPathLinePrefixEnd(line); locEnd > 0 {
		ws := 0
		for ws < locEnd && (line[ws] == ' ' || line[ws] == '\t') {
			ws++
		}
		if ws > 0 {
			out = appendMergedSpan(out, line[:ws], s.TextColor(base))
		}
		out = appendMergedSpan(out, line[ws:locEnd], s.TextColor(pal.link))
		cursor = locEnd
	}

	type kwSpec struct {
		word  string
		style s.Attr
	}
	specs := []kwSpec{
		{"ERROR", pal.errAttr},
		{"FATAL", pal.errAttr},
		{"FAIL", pal.errAttr},
		{"PASS", pal.successAttr},
		{"WARNING", pal.warnAttr},
		{"WARN", pal.warnAttr},
		{"✓", s.TextColor(pal.success)},
		{"✗", s.TextColor(pal.errCol)},
	}
	i := cursor
	segStart := cursor
	for i < len(line) {
		matched := false
		for _, sp := range specs {
			if strings.HasPrefix(line[i:], sp.word) {
				end := i + len(sp.word)
				if sp.word == "✓" || sp.word == "✗" || isWordBoundary(line, i, end) {
					if i > segStart {
						out = appendMergedSpan(out, line[segStart:i], s.TextColor(base))
					}
					out = appendMergedSpan(out, line[i:end], sp.style)
					i = end
					segStart = i
					matched = true
					break
				}
			}
		}
		if !matched {
			_, sz := utf8.DecodeRuneInString(line[i:])
			i += max(sz, 1)
		}
	}
	if segStart < len(line) {
		out = appendMergedSpan(out, line[segStart:], s.TextColor(base))
	}
	return out
}

func applyFindHighlightToSpans(spans []ui.Span, query string, highlightBG s.Color) []ui.Span {
	q := strings.TrimSpace(query)
	if q == "" || len(spans) == 0 {
		return spans
	}
	var joined strings.Builder
	for _, sp := range spans {
		joined.WriteString(sp.Text)
	}
	full := joined.String()
	if full == "" {
		return spans
	}
	qLow := strings.ToLower(q)
	_, ranges := findAllSubstringRangesFoldInto(full, qLow, isASCIIString(qLow), nil)
	if len(ranges) == 0 {
		return spans
	}
	hlAttr := s.Of(s.Background(highlightBG), s.Radius(2))
	out := make([]ui.Span, 0, len(spans)+len(ranges)*2)
	offset := 0
	ri := 0
	for _, sp := range spans {
		spStart := offset
		spEnd := offset + len(sp.Text)
		offset = spEnd
		for ri < len(ranges) && ranges[ri][1] <= spStart {
			ri++
		}
		if ri >= len(ranges) || ranges[ri][0] >= spEnd {
			out = append(out, sp)
			continue
		}
		pos := spStart
		for k := ri; k < len(ranges) && ranges[k][0] < spEnd; k++ {
			mStart := max(ranges[k][0], spStart)
			mEnd := min(ranges[k][1], spEnd)
			if mStart > pos {
				out = append(out, ui.Span{Text: sp.Text[pos-spStart : mStart-spStart], Style: sp.Style})
			}
			if mEnd > mStart {
				out = append(out, ui.Span{
					Text:  sp.Text[mStart-spStart : mEnd-spStart],
					Style: s.Of(sp.Style, hlAttr),
				})
			}
			pos = mEnd
		}
		if pos < spEnd {
			out = append(out, ui.Span{Text: sp.Text[pos-spStart:], Style: sp.Style})
		}
	}
	return out
}

type cachedOutputLine struct {
	text   string
	inSyn  uint64
	outSyn uint64
	inSGR  ansiSGRState
	outSGR ansiSGRState
	spans  []ui.Span
}

type toolOutputHighlightCache struct {
	text      string
	isError   bool
	isLight   bool
	baseColor s.Color
	linkColor s.Color
	mode      toolOutputMode
	lines     []cachedOutputLine
	out       []ui.Span
}

func (c *toolOutputHighlightCache) build(ct chatTokens, text string, isError bool) []ui.Span {
	baseInk := ct.MutedInk
	if isError {
		baseInk = ct.ErrorInk
	}
	if c.out != nil && c.text == text && c.isError == isError &&
		c.isLight == ct.IsLight && c.baseColor == baseInk && c.linkColor == ct.LinkInk {
		return c.out
	}
	mode := detectToolOutputMode(text)
	pal := resolveCommandHighlightPalette(ct)
	themeChanged := c.isError != isError || c.isLight != ct.IsLight ||
		c.baseColor != baseInk || c.linkColor != ct.LinkInk || c.mode != mode
	if themeChanged {
		c.lines = nil
	}
	c.text = text
	c.isError = isError
	c.isLight = ct.IsLight
	c.baseColor = baseInk
	c.linkColor = ct.LinkInk
	c.mode = mode

	if text == "" {
		c.lines = nil
		c.out = []ui.Span{{Text: " ", Style: s.TextColor(baseInk)}}
		return c.out
	}

	var synTok syntax.Tokenizer
	if mode == toolOutputDiff {
		if lang := syntax.LanguageNamed("diff"); lang != nil {
			synTok = lang.Tokenizer
		}
	} else if mode == toolOutputJSON {
		if lang := syntax.LanguageNamed("json"); lang != nil {
			synTok = lang.Tokenizer
		}
	}

	head := text
	tail := ""
	if len(head) > maxHighlightedOutputBytes {
		cut := strings.LastIndexByte(head[:maxHighlightedOutputBytes], '\n')
		if cut <= 0 {
			cut = maxHighlightedOutputBytes
		}
		tail = head[cut:]
		head = head[:cut]
	}

	rawLines := strings.Split(head, "\n")
	if len(rawLines) > maxHighlightedOutputLines {
		tail = "\n" + strings.Join(rawLines[maxHighlightedOutputLines:], "\n") + tail
		rawLines = rawLines[:maxHighlightedOutputLines]
	}

	nextLines := make([]cachedOutputLine, len(rawLines))
	var synState uint64
	var sgrState ansiSGRState
	totalSpans := 0
	for li, line := range rawLines {
		if li < len(c.lines) && c.lines[li].text == line && c.lines[li].inSyn == synState && c.lines[li].inSGR == sgrState {
			nextLines[li] = c.lines[li]
			synState = c.lines[li].outSyn
			sgrState = c.lines[li].outSGR
		} else {
			entry := cachedOutputLine{text: line, inSyn: synState, inSGR: sgrState}
			switch mode {
			case toolOutputANSI:
				entry.spans, sgrState = parseANSISGRLine(line, sgrState, pal, baseInk)
				entry.outSGR = sgrState
			case toolOutputDiff, toolOutputJSON:
				if synTok != nil {
					entry.spans, synState = tokenizeSyntaxLine(synTok, pal.cc, line, synState, baseInk)
					entry.outSyn = synState
				} else {
					entry.spans = []ui.Span{{Text: line, Style: s.TextColor(baseInk)}}
				}
			default:
				entry.spans = highlightSemanticOutputLine(line, pal, baseInk)
			}
			nextLines[li] = entry
		}
		totalSpans += len(nextLines[li].spans) + 1
	}
	c.lines = nextLines

	out := make([]ui.Span, 0, max(totalSpans+1, 1))
	for li, entry := range nextLines {
		if li > 0 {
			out = append(out, ui.Span{Text: "\n"})
		}
		out = append(out, entry.spans...)
	}
	if tail != "" {
		cleanTail := tail
		if mode == toolOutputANSI {
			cleanTail = stripAllANSIAndControls(tail)
		}
		out = append(out, ui.Span{Text: cleanTail, Style: s.TextColor(baseInk)})
	}
	if len(out) == 0 {
		out = append(out, ui.Span{Text: " ", Style: s.TextColor(baseInk)})
	}
	c.out = out
	return c.out
}

func stripAllANSIAndControls(text string) string {
	clean := sanitizeOutputLineKeepSGR(text)
	if !strings.Contains(clean, "\x1b[") {
		return clean
	}
	var b strings.Builder
	b.Grow(len(clean))
	for i := 0; i < len(clean); {
		if clean[i] == 0x1b && i+1 < len(clean) && clean[i+1] == '[' {
			j := i + 2
			for j < len(clean) && clean[j] != 'm' {
				j++
			}
			if j < len(clean) {
				i = j + 1
				continue
			}
		}
		b.WriteByte(clean[i])
		i++
	}
	return b.String()
}

func sameSpanSlicePtr(a, b []ui.Span) bool {
	if len(a) != len(b) {
		return false
	}
	if len(a) == 0 {
		return true
	}
	return &a[0] == &b[0]
}
