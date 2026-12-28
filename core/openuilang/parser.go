package openuilang

import (
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf16"
)

const MaxParseDepth = 128

var (
	ErrEmptyPatch   = errors.New("openuilang: patch contains no valid statements")
	ErrInvalidPatch = errors.New("openuilang: patch contains invalid statement")
	ErrMissingRoot  = errors.New("openuilang: merged source has no root statement")
)

type StmtKind uint8

const (
	StmtValue StmtKind = iota
	StmtState
	StmtQuery
	StmtMutation
)

type Expr interface {
	exprNode()
}

type LiteralExpr struct {
	Value any
}

func (*LiteralExpr) exprNode() {}

type RefExpr struct {
	Name string
}

func (*RefExpr) exprNode() {}

type ArrayExpr struct {
	Elements []Expr
}

func (*ArrayExpr) exprNode() {}

type ObjectEntry struct {
	Key   string
	Value Expr
}

type ObjectExpr struct {
	Entries []ObjectEntry
}

func (*ObjectExpr) exprNode() {}

type CallExpr struct {
	Name   string
	IsFunc bool
	Args   []Expr
}

func (*CallExpr) exprNode() {}

type UnaryExpr struct {
	Op      string
	Operand Expr
}

func (*UnaryExpr) exprNode() {}

type BinaryExpr struct {
	Op    string
	Left  Expr
	Right Expr
}

func (*BinaryExpr) exprNode() {}

type TernaryExpr struct {
	Cond Expr
	Then Expr
	Else Expr
}

func (*TernaryExpr) exprNode() {}

type MemberExpr struct {
	Target Expr
	Field  string
}

func (*MemberExpr) exprNode() {}

type IndexExpr struct {
	Target Expr
	Index  Expr
}

func (*IndexExpr) exprNode() {}

type BindAssignExpr struct {
	Name  string
	Value Expr
}

func (*BindAssignExpr) exprNode() {}

type Statement struct {
	Name string
	Kind StmtKind
	Expr Expr
	Raw  string
}

// PrepareSource strips ]]>openui: markers, extracts fences, strips non-string comments, and trims.
func PrepareSource(raw string) string {
	text := stripProtocolLines(raw)
	extracted := extractFences(text)
	stripped := stripComments(extracted)
	return strings.TrimSpace(stripped)
}

func stripProtocolLines(raw string) string {
	if !strings.Contains(raw, "]]>openui:") {
		if strings.Contains(raw, "\r\n") {
			return strings.ReplaceAll(raw, "\r\n", "\n")
		}
		return raw
	}
	norm := raw
	if strings.Contains(norm, "\r\n") {
		norm = strings.ReplaceAll(norm, "\r\n", "\n")
	}
	lines := strings.Split(norm, "\n")
	out := make([]string, 0, len(lines))
	skipContext := false
	for _, ln := range lines {
		if strings.HasPrefix(ln, "]]>openui:") {
			tag := strings.TrimPrefix(ln, "]]>openui:")
			if strings.HasPrefix(tag, "context") {
				skipContext = true
			} else if strings.HasPrefix(tag, "content") || strings.HasPrefix(tag, "end") {
				skipContext = false
			}
			continue
		}
		if skipContext {
			continue
		}
		out = append(out, ln)
	}
	return strings.Join(out, "\n")
}

// IsStatementStartLine reports whether line starts a top-level statement assignment.
func IsStatementStartLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return false
	}
	i := 0
	if trimmed[0] == '$' {
		i = 1
	}
	if i >= len(trimmed) || !IsIdentStart(trimmed[i]) {
		return false
	}
	i = ScanIdentEnd(trimmed, i+1)
	for i < len(trimmed) && (trimmed[i] == ' ' || trimmed[i] == '\t') {
		i++
	}
	if i >= len(trimmed) || trimmed[i] != '=' {
		return false
	}
	return i+1 >= len(trimmed) || trimmed[i+1] != '='
}

func advanceQuoteState(line string, quote byte) byte {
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

// IsFenceLine parses a markdown triple-backtick fence delimiter line.
func IsFenceLine(line string) (tag string, inlineCode string, ok bool) {
	trimmed := strings.TrimLeft(line, " \t")
	if !strings.HasPrefix(trimmed, "```") {
		return "", "", false
	}
	rest := trimmed[3:]
	if strings.Contains(rest, "```") {
		return "", "", false
	}
	restTrim := strings.TrimSpace(rest)
	if restTrim == "" {
		return "", "", true
	}
	fields := strings.SplitN(restTrim, " ", 2)
	tag = strings.TrimSpace(fields[0])
	if len(fields) == 2 {
		inlineCode = strings.TrimSpace(fields[1])
	}
	return tag, inlineCode, true
}

func extractFences(raw string) string {
	if !strings.Contains(raw, "```") {
		if strings.Contains(raw, "\r\n") {
			return strings.ReplaceAll(raw, "\r\n", "\n")
		}
		return raw
	}
	norm := raw
	if strings.Contains(norm, "\r\n") {
		norm = strings.ReplaceAll(norm, "\r\n", "\n")
	}
	lines := strings.Split(norm, "\n")
	type block struct {
		tag     string
		lines   []string
		hasStmt bool
	}
	var blocks []block
	var outside []string
	inBlock := false
	var quote byte
	var cur block

	for _, ln := range lines {
		if inBlock {
			if quote == 0 {
				if _, _, ok := IsFenceLine(ln); ok {
					blocks = append(blocks, cur)
					cur = block{}
					inBlock = false
					continue
				}
			}
			cur.lines = append(cur.lines, ln)
			if !cur.hasStmt && IsStatementStartLine(ln) {
				cur.hasStmt = true
			}
			if quote != 0 || cur.hasStmt {
				quote = advanceQuoteState(ln, quote)
			}
			continue
		}
		if quote == 0 {
			if tag, inline, ok := IsFenceLine(ln); ok {
				inBlock = true
				cur = block{tag: strings.ToLower(tag)}
				if inline != "" {
					cur.lines = append(cur.lines, inline)
					if IsStatementStartLine(inline) {
						cur.hasStmt = true
						quote = advanceQuoteState(inline, 0)
					}
				}
				continue
			}
		}
		outside = append(outside, ln)
		if quote != 0 || IsStatementStartLine(ln) {
			quote = advanceQuoteState(ln, quote)
		}
	}
	if inBlock {
		blocks = append(blocks, cur)
	}

	var codeBlocks []string
	var stmtBlocks []string
	for _, b := range blocks {
		if b.tag == "openui-js" {
			continue
		}
		joined := strings.Join(b.lines, "\n")
		if firstCodeLineIsStatement(b.lines) {
			stmtBlocks = append(stmtBlocks, joined)
		}
		codeBlocks = append(codeBlocks, joined)
	}
	if len(stmtBlocks) > 0 {
		return strings.Join(stmtBlocks, "\n")
	}
	for _, ln := range outside {
		if IsStatementStartLine(ln) {
			return strings.Join(outside, "\n")
		}
	}
	if len(codeBlocks) > 0 {
		return strings.Join(codeBlocks, "\n")
	}
	return strings.Join(outside, "\n")
}

func firstCodeLineIsStatement(lines []string) bool {
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "" || strings.HasPrefix(t, "//") || strings.HasPrefix(t, "#") {
			continue
		}
		return IsStatementStartLine(t)
	}
	return false
}

func stripComments(src string) string {
	if !strings.ContainsAny(src, "#/") {
		return src
	}
	var b strings.Builder
	b.Grow(len(src))
	var quote byte
	esc := false
	for i := 0; i < len(src); i++ {
		ch := src[i]
		if quote != 0 {
			b.WriteByte(ch)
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
		if ch == '"' || ch == '\'' {
			quote = ch
			b.WriteByte(ch)
			continue
		}
		if ch == '#' || (ch == '/' && i+1 < len(src) && src[i+1] == '/') {
			for i < len(src) && src[i] != '\n' {
				i++
			}
			if i < len(src) && src[i] == '\n' {
				b.WriteByte('\n')
			}
			continue
		}
		b.WriteByte(ch)
	}
	return b.String()
}

// SplitStatements splits prepared OpenUI source into complete top-level statements and a pending tail.
func SplitStatements(prepared string, eof bool) (completed []string, pending string) {
	completed, pending, _ = SplitStatementsFrom(prepared, 0, eof)
	return completed, pending
}

// SplitStatementsFrom incrementally splits prepared source starting at startOffset and returns the new completed end offset.
func SplitStatementsFrom(prepared string, startOffset int, eof bool) (completed []string, pending string, completedEnd int) {
	if startOffset < 0 || startOffset >= len(prepared) {
		return nil, "", startOffset
	}
	s := prepared[startOffset:]
	completedEnd = startOffset

	var stackBuf [16]byte
	bracketStack := stackBuf[:0]
	var quote byte
	esc := false
	ternaryOpen := 0
	ternaryAwaitColon := 0
	ternaryNeedOperand := false

	completeTernaryOperand := func() {
		ternaryNeedOperand = false
		if ternaryOpen > ternaryAwaitColon {
			ternaryOpen--
		}
	}

	updateLineState := func(line string) {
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
					if len(bracketStack) == 0 && ternaryNeedOperand {
						completeTernaryOperand()
					}
				}
				continue
			}
			if ch == '"' || ch == '\'' {
				quote = ch
				continue
			}
			switch ch {
			case '(', '[', '{':
				bracketStack = append(bracketStack, ch)
			case ')', ']', '}':
				if len(bracketStack) > 0 && MatchingClose(bracketStack[len(bracketStack)-1]) == ch {
					bracketStack = bracketStack[:len(bracketStack)-1]
					if len(bracketStack) == 0 && ternaryNeedOperand {
						completeTernaryOperand()
					}
				}
			case '?':
				if len(bracketStack) == 0 {
					ternaryOpen++
					ternaryAwaitColon++
					ternaryNeedOperand = true
				}
			case ':':
				if len(bracketStack) == 0 && ternaryAwaitColon > 0 {
					ternaryAwaitColon--
					ternaryNeedOperand = true
				}
			default:
				if len(bracketStack) == 0 && ternaryNeedOperand && ch != ' ' && ch != '\t' && ch != '\r' {
					if IsIdentStart(ch) || ch == '$' || ch == '@' || (ch >= '0' && ch <= '9') {
						for i+1 < len(line) && (isIdentPart(line[i+1]) || line[i+1] == '.') {
							i++
						}
						completeTernaryOperand()
					}
				}
			}
		}
		esc = false
	}

	nextNonEmptyFirst := func(fromByte int) (byte, bool) {
		for j := fromByte; j < len(s); {
			nl := strings.IndexByte(s[j:], '\n')
			var ln string
			if nl < 0 {
				ln = s[j:]
			} else {
				ln = s[j : j+nl]
			}
			t := strings.TrimSpace(ln)
			if t != "" {
				return t[0], true
			}
			if nl < 0 {
				break
			}
			j += nl + 1
		}
		return 0, false
	}

	stmtStart := -1
	stmtEnd := 0
	for pos := 0; pos < len(s); {
		nl := strings.IndexByte(s[pos:], '\n')
		hasNewline := nl >= 0
		var lineEnd int
		var nextPos int
		if hasNewline {
			lineEnd = pos + nl
			nextPos = lineEnd + 1
		} else {
			lineEnd = len(s)
			nextPos = len(s)
		}
		ln := s[pos:lineEnd]
		if stmtStart < 0 && strings.TrimSpace(ln) == "" {
			if !hasNewline {
				break
			}
			pos = nextPos
			completedEnd = startOffset + pos
			continue
		}
		if stmtStart < 0 {
			stmtStart = pos
		}
		stmtEnd = lineEnd
		updateLineState(ln)

		if !hasNewline && !eof {
			break
		}
		if quote != 0 || len(bracketStack) > 0 || ternaryOpen > 0 || ternaryAwaitColon > 0 || ternaryNeedOperand {
			if !hasNewline {
				break
			}
			pos = nextPos
			continue
		}
		ch, ok := nextNonEmptyFirst(nextPos)
		if !ok && !eof {
			break
		}
		if ok && ch == '?' {
			if !hasNewline {
				break
			}
			pos = nextPos
			continue
		}
		completed = append(completed, s[stmtStart:stmtEnd])
		stmtStart = -1
		completedEnd = startOffset + nextPos
		if !hasNewline {
			break
		}
		pos = nextPos
	}

	if stmtStart >= 0 {
		chunk := s[stmtStart:stmtEnd]
		if eof {
			completed = append(completed, chunk)
			completedEnd = len(prepared)
		} else {
			pending = chunk
		}
	}
	return completed, pending, completedEnd
}

// MatchingClose returns the matching closing delimiter for '(', '[', or '{'.
func MatchingClose(open byte) byte {
	switch open {
	case '(':
		return ')'
	case '[':
		return ']'
	case '{':
		return '}'
	default:
		return 0
	}
}

// ImplicitClose closes unterminated strings and open brackets in reverse order (OpenUI spec 4.2).
func ImplicitClose(src string) (string, bool) {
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
		if ch == '"' || ch == '\'' {
			quote = ch
			continue
		}
		switch ch {
		case '(', '[', '{':
			stack = append(stack, ch)
		case ')', ']', '}':
			if len(stack) > 0 && MatchingClose(stack[len(stack)-1]) == ch {
				stack = stack[:len(stack)-1]
			}
		}
	}
	if quote == 0 && len(stack) == 0 {
		return src, false
	}
	var b strings.Builder
	b.WriteString(src)
	if quote != 0 {
		if esc {
			b.WriteByte('\\')
		}
		b.WriteByte(quote)
	}
	for i := len(stack) - 1; i >= 0; i-- {
		b.WriteByte(MatchingClose(stack[i]))
	}
	return b.String(), true
}

type tokKind uint8

const (
	tokEOF tokKind = iota
	tokIdent
	tokComponent
	tokState
	tokFunc
	tokString
	tokNumber
	tokBool
	tokNull
	tokOp
	tokPunct
)

type token struct {
	kind    tokKind
	lit     string
	numVal  float64
	numBad  bool
	boolVal bool
}

const maxPooledTokenSliceCap = 512

var tokenSlicePool = sync.Pool{
	New: func() any {
		s := make([]token, 0, 64)
		return &s
	},
}

func getTokenSlice(srcLen int) *[]token {
	sp := tokenSlicePool.Get().(*[]token)
	s := (*sp)[:0]
	want := srcLen/3 + 4
	if cap(s) < want {
		s = make([]token, 0, want)
	}
	*sp = s
	return sp
}

func putTokenSlice(sp *[]token) {
	if sp == nil {
		return
	}
	s := *sp
	if cap(s) <= maxPooledTokenSliceCap {
		clear(s)
		*sp = s[:0]
		tokenSlicePool.Put(sp)
	}
}

func lexStatement(src string) []token {
	return lexStatementInto(src, make([]token, 0, len(src)/3+4))
}

func lexStatementInto(src string, out []token) []token {
	n := len(src)
	out = out[:0]
	prevWasValue := false

	for i := 0; i < n; {
		ch := src[i]
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			i++
			continue
		}
		if ch == '"' || ch == '\'' {
			val, next := lexString(src, i)
			out = append(out, token{kind: tokString, lit: val})
			prevWasValue = true
			i = next
			continue
		}
		if ch == '$' && i+1 < n && IsIdentStart(src[i+1]) {
			j := ScanIdentEnd(src, i+2)
			out = append(out, token{kind: tokState, lit: src[i:j]})
			prevWasValue = true
			i = j
			continue
		}
		if ch == '@' && i+1 < n && IsIdentStart(src[i+1]) {
			j := ScanIdentEnd(src, i+2)
			out = append(out, token{kind: tokFunc, lit: src[i+1 : j]})
			prevWasValue = false
			i = j
			continue
		}
		if (ch >= '0' && ch <= '9') ||
			(ch == '-' && !prevWasValue && i+1 < n && src[i+1] >= '0' && src[i+1] <= '9') {
			tok, next := lexNumber(src, i)
			out = append(out, tok)
			prevWasValue = true
			i = next
			continue
		}
		if IsIdentStart(ch) {
			j := ScanIdentEnd(src, i+1)
			word := src[i:j]
			switch word {
			case "true":
				out = append(out, token{kind: tokBool, lit: word, boolVal: true})
			case "false":
				out = append(out, token{kind: tokBool, lit: word, boolVal: false})
			case "null":
				out = append(out, token{kind: tokNull, lit: word})
			default:
				if ch >= 'A' && ch <= 'Z' {
					out = append(out, token{kind: tokComponent, lit: word})
				} else {
					out = append(out, token{kind: tokIdent, lit: word})
				}
			}
			prevWasValue = true
			i = j
			continue
		}
		if i+1 < n {
			two := src[i : i+2]
			switch two {
			case "==", "!=", ">=", "<=", "&&", "||":
				out = append(out, token{kind: tokOp, lit: two})
				prevWasValue = false
				i += 2
				continue
			}
		}
		switch ch {
		case '&':
			out = append(out, token{kind: tokOp, lit: "&&"})
			prevWasValue = false
			i++
		case '|':
			out = append(out, token{kind: tokOp, lit: "||"})
			prevWasValue = false
			i++
		case '=', '>', '<', '+', '-', '*', '/', '%', '!', '?', ':':
			out = append(out, token{kind: tokOp, lit: src[i : i+1]})
			prevWasValue = false
			i++
		case '(', '[', '{', ',', '.':
			out = append(out, token{kind: tokPunct, lit: src[i : i+1]})
			prevWasValue = false
			i++
		case ')', ']':
			out = append(out, token{kind: tokPunct, lit: src[i : i+1]})
			prevWasValue = true
			i++
		case '}':
			out = append(out, token{kind: tokPunct, lit: "}"})
			prevWasValue = false
			i++
		default:
			i++
		}
	}
	out = append(out, token{kind: tokEOF})
	return out
}

func lexString(src string, start int) (string, int) {
	quote := src[start]
	i := start + 1
	for i < len(src) {
		ch := src[i]
		if ch == quote {
			return src[start+1 : i], i + 1
		}
		if ch == '\\' {
			break
		}
		i++
	}
	if i >= len(src) {
		return src[start+1 : i], i
	}
	var b strings.Builder
	b.Grow(i - start)
	b.WriteString(src[start+1 : i])
	for i < len(src) {
		ch := src[i]
		if ch == quote {
			return b.String(), i + 1
		}
		if ch == '\\' && i+1 < len(src) {
			next := src[i+1]
			if quote == '"' {
				switch next {
				case 'n':
					b.WriteByte('\n')
					i += 2
				case 't':
					b.WriteByte('\t')
					i += 2
				case 'r':
					b.WriteByte('\r')
					i += 2
				case 'b':
					b.WriteByte('\b')
					i += 2
				case 'f':
					b.WriteByte('\f')
					i += 2
				case '"', '\\', '/':
					b.WriteByte(next)
					i += 2
				case 'u':
					if i+6 <= len(src) {
						if v, err := strconv.ParseUint(src[i+2:i+6], 16, 16); err == nil {
							r := rune(v)
							if utf16.IsSurrogate(r) && i+12 <= len(src) && src[i+6] == '\\' && src[i+7] == 'u' {
								if v2, err2 := strconv.ParseUint(src[i+8:i+12], 16, 16); err2 == nil {
									b.WriteRune(utf16.DecodeRune(r, rune(v2)))
									i += 12
									continue
								}
							}
							b.WriteRune(r)
							i += 6
							continue
						}
					}
					b.WriteByte(next)
					i += 2
				default:
					b.WriteByte(next)
					i += 2
				}
			} else {
				switch next {
				case '\'':
					b.WriteByte('\'')
				case '\\':
					b.WriteByte('\\')
				case 'n':
					b.WriteByte('\n')
				case 't':
					b.WriteByte('\t')
				default:
					b.WriteByte('\\')
					b.WriteByte(next)
				}
				i += 2
			}
			continue
		}
		b.WriteByte(ch)
		i++
	}
	return b.String(), i
}

func lexNumber(src string, start int) (token, int) {
	i := start
	n := len(src)
	if src[i] == '-' {
		i++
	}
	for i < n && src[i] >= '0' && src[i] <= '9' {
		i++
	}
	if i+1 < n && src[i] == '.' && src[i+1] >= '0' && src[i+1] <= '9' {
		i++
		for i < n && src[i] >= '0' && src[i] <= '9' {
			i++
		}
	}
	bad := false
	if i < n && (src[i] == 'e' || src[i] == 'E') {
		i++
		if i < n && (src[i] == '+' || src[i] == '-') {
			i++
		}
		expStart := i
		for i < n && src[i] >= '0' && src[i] <= '9' {
			i++
		}
		if i == expStart {
			bad = true
		}
	}
	lit := src[start:i]
	val, err := strconv.ParseFloat(lit, 64)
	if err != nil || math.IsNaN(val) || math.IsInf(val, 0) {
		bad = true
		val = 0
	}
	return token{kind: tokNumber, lit: lit, numVal: val, numBad: bad}, i
}

// IsIdentStart reports whether b can start an OpenUI identifier.
func IsIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isIdentPart(b byte) bool {
	return IsIdentStart(b) || (b >= '0' && b <= '9')
}

// ScanIdentEnd scans identifier continuation bytes from start and returns the end offset.
func ScanIdentEnd(src string, start int) int {
	for start < len(src) && isIdentPart(src[start]) {
		start++
	}
	return start
}

type exprParser struct {
	toks     []token
	pos      int
	depth    int
	tooDeep  bool
	hadError bool
}

func (p *exprParser) peek() token {
	if p.pos >= len(p.toks) {
		return token{kind: tokEOF}
	}
	return p.toks[p.pos]
}

func (p *exprParser) next() token {
	t := p.peek()
	if p.pos < len(p.toks) {
		p.pos++
	}
	return t
}

func (p *exprParser) matchOp(op string) bool {
	if t := p.peek(); t.kind == tokOp && t.lit == op {
		p.pos++
		return true
	}
	return false
}

func (p *exprParser) matchPunct(ch string) bool {
	if t := p.peek(); t.kind == tokPunct && t.lit == ch {
		p.pos++
		return true
	}
	return false
}

// ParseStatement parses a single top-level OpenUI assignment statement.
func ParseStatement(raw string) (*Statement, bool) {
	return parseStatement(raw, false)
}

func parseStatement(raw string, strict bool) (*Statement, bool) {
	if strict {
		if _, wasClosed := ImplicitClose(raw); wasClosed {
			return nil, false
		}
	}
	sp := getTokenSlice(len(raw))
	toks := lexStatementInto(raw, *sp)
	*sp = toks
	defer putTokenSlice(sp)
	if len(toks) < 3 {
		return nil, false
	}
	head := toks[0]
	if head.kind != tokIdent && head.kind != tokComponent && head.kind != tokState {
		return nil, false
	}
	if toks[1].kind != tokOp || toks[1].lit != "=" {
		return nil, false
	}
	p := &exprParser{toks: toks, pos: 2}
	expr, ok := p.parseExpr()
	if !ok || expr == nil || p.tooDeep {
		return nil, false
	}
	if strict && (p.hadError || p.peek().kind != tokEOF) {
		return nil, false
	}
	kind := classifyStatement(head.lit, expr)
	return &Statement{Name: head.lit, Kind: kind, Expr: expr, Raw: raw}, true
}

func classifyStatement(name string, expr Expr) StmtKind {
	if call, ok := expr.(*CallExpr); ok && !call.IsFunc {
		if call.Name == "Query" {
			return StmtQuery
		}
		if call.Name == "Mutation" {
			return StmtMutation
		}
	}
	if strings.HasPrefix(name, "$") {
		return StmtState
	}
	return StmtValue
}

func (p *exprParser) parseExpr() (Expr, bool) {
	if p.tooDeep || p.depth >= MaxParseDepth {
		p.tooDeep = true
		return nil, false
	}
	p.depth++
	defer func() { p.depth-- }()
	return p.parseTernary()
}

func (p *exprParser) parseTernary() (Expr, bool) {
	if p.tooDeep || p.depth >= MaxParseDepth {
		p.tooDeep = true
		return nil, false
	}
	p.depth++
	defer func() { p.depth-- }()
	cond, ok := p.parseBinary(0)
	if !ok {
		return nil, false
	}
	if !p.matchOp("?") {
		return cond, true
	}
	thenE, ok := p.parseTernary()
	if !ok {
		return nil, false
	}
	if !p.matchOp(":") {
		return nil, false
	}
	elseE, ok := p.parseTernary()
	if !ok {
		return nil, false
	}
	return &TernaryExpr{Cond: cond, Then: thenE, Else: elseE}, true
}

var binaryPrecedence = [][]string{
	{"||"},
	{"&&"},
	{"==", "!="},
	{">", "<", ">=", "<="},
	{"+", "-"},
	{"*", "/", "%"},
}

func (p *exprParser) parseBinary(tier int) (Expr, bool) {
	if tier >= len(binaryPrecedence) {
		return p.parseUnary()
	}
	left, ok := p.parseBinary(tier + 1)
	if !ok {
		return nil, false
	}
	ops := binaryPrecedence[tier]
	for {
		t := p.peek()
		if t.kind != tokOp || !slices.Contains(ops, t.lit) {
			break
		}
		p.next()
		right, ok := p.parseBinary(tier + 1)
		if !ok {
			return nil, false
		}
		left = &BinaryExpr{Op: t.lit, Left: left, Right: right}
	}
	return left, true
}

func (p *exprParser) parseUnary() (Expr, bool) {
	t := p.peek()
	if t.kind == tokOp && (t.lit == "!" || t.lit == "-") {
		if p.tooDeep || p.depth >= MaxParseDepth {
			p.tooDeep = true
			return nil, false
		}
		p.depth++
		defer func() { p.depth-- }()
		p.next()
		sub, ok := p.parseUnary()
		if !ok {
			return nil, false
		}
		return &UnaryExpr{Op: t.lit, Operand: sub}, true
	}
	return p.parsePostfix()
}

func (p *exprParser) parsePostfix() (Expr, bool) {
	expr, ok := p.parsePrimary()
	if !ok {
		return nil, false
	}
	for {
		if p.matchPunct(".") {
			field := p.parseKeyOrField()
			expr = &MemberExpr{Target: expr, Field: field}
			continue
		}
		if p.matchPunct("[") {
			idx, ok := p.parseExpr()
			if !ok {
				return nil, false
			}
			if !p.matchPunct("]") {
				p.hadError = true
			}
			expr = &IndexExpr{Target: expr, Index: idx}
			continue
		}
		break
	}
	return expr, true
}

func (p *exprParser) parseKeyOrField() string {
	t := p.next()
	switch t.kind {
	case tokIdent, tokComponent, tokString, tokNumber, tokBool, tokNull:
		return t.lit
	case tokState:
		return strings.TrimPrefix(t.lit, "$")
	default:
		p.hadError = true
		return "?"
	}
}

func (p *exprParser) parsePrimary() (Expr, bool) {
	t := p.peek()
	switch t.kind {
	case tokString:
		p.next()
		return &LiteralExpr{Value: t.lit}, true
	case tokNumber:
		p.next()
		if t.numBad {
			p.hadError = true
			return &LiteralExpr{Value: nil}, true
		}
		return &LiteralExpr{Value: t.numVal}, true
	case tokBool:
		p.next()
		return &LiteralExpr{Value: t.boolVal}, true
	case tokNull:
		p.next()
		return &LiteralExpr{Value: nil}, true
	case tokState:
		p.next()
		if p.matchOp("=") {
			val, ok := p.parseExpr()
			if !ok {
				return nil, false
			}
			return &BindAssignExpr{Name: t.lit, Value: val}, true
		}
		return &RefExpr{Name: t.lit}, true
	case tokIdent:
		p.next()
		return &RefExpr{Name: t.lit}, true
	case tokComponent:
		p.next()
		if p.matchPunct("(") {
			args := p.parseArgList(")")
			return &CallExpr{Name: t.lit, IsFunc: false, Args: args}, true
		}
		return &RefExpr{Name: t.lit}, true
	case tokFunc:
		p.next()
		if p.matchPunct("(") {
			args := p.parseArgList(")")
			return &CallExpr{Name: t.lit, IsFunc: true, Args: args}, true
		}
		return &RefExpr{Name: "@" + t.lit}, true
	case tokPunct:
		switch t.lit {
		case "(":
			p.next()
			inner, ok := p.parseExpr()
			if !ok {
				return nil, false
			}
			if !p.matchPunct(")") {
				p.hadError = true
			}
			return inner, true
		case "[":
			p.next()
			elems := p.parseArgList("]")
			return &ArrayExpr{Elements: elems}, true
		case "{":
			p.next()
			return p.parseObject(), true
		}
	}
	return nil, false
}

func (p *exprParser) parseArgList(closer string) []Expr {
	var args []Expr
	for {
		if p.tooDeep || p.matchPunct(closer) {
			break
		}
		if p.peek().kind == tokEOF {
			p.hadError = true
			break
		}
		if p.matchPunct(",") {
			continue
		}
		arg, ok := p.parseExpr()
		if !ok {
			p.hadError = true
			p.next()
			continue
		}
		args = append(args, arg)
		if !p.matchPunct(",") && p.peek().kind != tokEOF &&
			!(p.peek().kind == tokPunct && p.peek().lit == closer) {
			p.hadError = true
		}
	}
	return args
}

func (p *exprParser) parseObject() *ObjectExpr {
	obj := &ObjectExpr{}
	for {
		if p.tooDeep || p.matchPunct("}") {
			break
		}
		if p.peek().kind == tokEOF {
			p.hadError = true
			break
		}
		if p.matchPunct(",") {
			continue
		}
		key := p.parseKeyOrField()
		if !p.matchOp(":") {
			p.hadError = true
			continue
		}
		val, ok := p.parseExpr()
		if !ok {
			p.hadError = true
			continue
		}
		obj.Entries = append(obj.Entries, ObjectEntry{Key: key, Value: val})
		if !p.matchPunct(",") && p.peek().kind != tokEOF &&
			!(p.peek().kind == tokPunct && p.peek().lit == "}") {
			p.hadError = true
		}
	}
	return obj
}

func isNullLiteral(expr Expr) bool {
	lit, ok := expr.(*LiteralExpr)
	return ok && lit.Value == nil
}

// StatementNames returns ordered, deduplicated top-level statement names parsed from src.
func StatementNames(src string) []string {
	prepared := PrepareSource(src)
	chunks, _ := SplitStatements(prepared, true)
	var order []string
	seen := make(map[string]struct{}, len(chunks))
	for _, ch := range chunks {
		closed, _ := ImplicitClose(ch)
		st, ok := ParseStatement(closed)
		if !ok {
			continue
		}
		if _, exists := seen[st.Name]; !exists {
			seen[st.Name] = struct{}{}
			order = append(order, st.Name)
		}
	}
	return order
}

func isValidRootStmt(st *Statement) bool {
	return st != nil && st.Kind == StmtValue && !isNullLiteral(st.Expr)
}

// HasRoot reports whether src defines a valid non-null root statement.
func HasRoot(src string) bool {
	prepared := PrepareSource(src)
	chunks, _ := SplitStatements(prepared, true)
	var rootStmt *Statement
	for _, ch := range chunks {
		closed, _ := ImplicitClose(ch)
		st, ok := ParseStatement(closed)
		if !ok {
			continue
		}
		if st.Name == "root" {
			rootStmt = st
		}
	}
	return isValidRootStmt(rootStmt)
}

// MergePatch merges patchSource into baseSource, deleting `name = null` targets
// and GC'ing statements unreachable from root when root exists.
func MergePatch(baseSource, patchSource string) (string, []string) {
	merged, names, _ := applyMergePatch(baseSource, patchSource, false)
	return merged, names
}

// MergePatchChecked merges patchSource into baseSource and fails closed if
// patchSource is empty, contains invalid syntax, or lacks a valid root.
func MergePatchChecked(baseSource, patchSource string) (merged string, names []string, err error) {
	return applyMergePatch(baseSource, patchSource, true)
}

func applyMergePatch(baseSource, patchSource string, checked bool) (string, []string, error) {
	patchChunks, _ := SplitStatements(PrepareSource(patchSource), true)
	if checked && len(patchChunks) == 0 {
		return "", nil, ErrEmptyPatch
	}

	type entry struct {
		name string
		raw  string
		stmt *Statement
	}
	parsedPatch := make([]entry, 0, len(patchChunks))
	for _, ch := range patchChunks {
		var (
			st *Statement
			ok bool
		)
		if checked {
			st, ok = parseStatement(ch, true)
			if !ok {
				return "", nil, ErrInvalidPatch
			}
		} else {
			closed, _ := ImplicitClose(ch)
			st, ok = ParseStatement(closed)
			if !ok {
				continue
			}
		}
		parsedPatch = append(parsedPatch, entry{name: st.Name, raw: strings.TrimSpace(ch), stmt: st})
	}

	var order []string
	seenInOrder := make(map[string]bool)
	byName := make(map[string]*entry)
	upsert := func(ent entry, allowDelete bool) {
		if allowDelete && isNullLiteral(ent.stmt.Expr) {
			delete(byName, ent.name)
			return
		}
		if !seenInOrder[ent.name] {
			seenInOrder[ent.name] = true
			order = append(order, ent.name)
		}
		copyEnt := ent
		byName[ent.name] = &copyEnt
	}

	baseChunks, _ := SplitStatements(PrepareSource(baseSource), true)
	for _, ch := range baseChunks {
		closed, _ := ImplicitClose(ch)
		if st, ok := ParseStatement(closed); ok {
			upsert(entry{name: st.Name, raw: strings.TrimSpace(ch), stmt: st}, false)
		}
	}
	for _, ent := range parsedPatch {
		upsert(ent, true)
	}

	rootEnt, hasRoot := byName["root"]
	validRoot := hasRoot && isValidRootStmt(rootEnt.stmt)
	if checked && !validRoot {
		return "", nil, ErrMissingRoot
	}
	if validRoot {
		reachable := make(map[string]bool)
		var walk func(name string)
		walk = func(name string) {
			if reachable[name] {
				return
			}
			ent, ok := byName[name]
			if !ok {
				return
			}
			reachable[name] = true
			for _, ref := range CollectExprRefs(ent.stmt.Expr) {
				walk(ref)
			}
		}
		walk("root")
		for _, ent := range byName {
			if ent.stmt.Kind == StmtState || ent.stmt.Kind == StmtQuery || ent.stmt.Kind == StmtMutation {
				walk(ent.name)
			}
		}
		for name := range byName {
			if !reachable[name] {
				delete(byName, name)
			}
		}
	}

	var keptNames []string
	var lines []string
	for _, name := range order {
		if ent, ok := byName[name]; ok {
			keptNames = append(keptNames, name)
			lines = append(lines, ent.raw)
		}
	}
	return strings.Join(lines, "\n"), keptNames, nil
}

// WalkExpr traverses an AST expression tree up to MaxParseDepth in pre-order.
func WalkExpr(e Expr, depth int, pre func(Expr, int) bool) {
	if e == nil || depth >= MaxParseDepth {
		return
	}
	depth++
	if pre != nil && !pre(e, depth) {
		return
	}
	switch x := e.(type) {
	case *ArrayExpr:
		for _, el := range x.Elements {
			WalkExpr(el, depth, pre)
		}
	case *ObjectExpr:
		for _, ent := range x.Entries {
			WalkExpr(ent.Value, depth, pre)
		}
	case *CallExpr:
		for _, a := range x.Args {
			WalkExpr(a, depth, pre)
		}
	case *UnaryExpr:
		WalkExpr(x.Operand, depth, pre)
	case *BinaryExpr:
		WalkExpr(x.Left, depth, pre)
		WalkExpr(x.Right, depth, pre)
	case *TernaryExpr:
		WalkExpr(x.Cond, depth, pre)
		WalkExpr(x.Then, depth, pre)
		WalkExpr(x.Else, depth, pre)
	case *MemberExpr:
		WalkExpr(x.Target, depth, pre)
	case *IndexExpr:
		WalkExpr(x.Target, depth, pre)
		WalkExpr(x.Index, depth, pre)
	case *BindAssignExpr:
		WalkExpr(x.Value, depth, pre)
	}
}

// CollectExprRefs returns all identifier and state-binding names referenced by expr.
func CollectExprRefs(expr Expr) []string {
	var refs []string
	WalkExpr(expr, 0, func(e Expr, _ int) bool {
		switch x := e.(type) {
		case *RefExpr:
			refs = append(refs, x.Name)
		case *BindAssignExpr:
			refs = append(refs, x.Name)
		}
		return true
	})
	return refs
}
