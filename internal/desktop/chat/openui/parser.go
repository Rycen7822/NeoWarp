package openui

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// StmtKind classifies a parsed OpenUI statement per spec section 2.1.
type StmtKind uint8

const (
	StmtValue StmtKind = iota
	StmtState
	StmtQuery
	StmtMutation
)

// Expr is a parsed OpenUI Lang 1.0 AST expression node.
type Expr interface {
	exprNode()
}

// LiteralExpr represents a string, number, boolean, or null literal.
type LiteralExpr struct {
	Value any
}

func (*LiteralExpr) exprNode() {}

// RefExpr represents an identifier or $state variable reference.
type RefExpr struct {
	Name string
}

func (*RefExpr) exprNode() {}

// ArrayExpr represents an array literal [a, b, ...].
type ArrayExpr struct {
	Elements []Expr
}

func (*ArrayExpr) exprNode() {}

// ObjectEntry is one key-value pair inside an ObjectExpr.
type ObjectEntry struct {
	Key   string
	Value Expr
}

// ObjectExpr represents an object literal { k: v, ... }.
type ObjectExpr struct {
	Entries []ObjectEntry
}

func (*ObjectExpr) exprNode() {}

// CallExpr represents a component call or @function/@action call.
type CallExpr struct {
	Name   string
	IsFunc bool
	Args   []Expr
}

func (*CallExpr) exprNode() {}

// UnaryExpr represents !expr or -expr.
type UnaryExpr struct {
	Op      string
	Operand Expr
}

func (*UnaryExpr) exprNode() {}

// BinaryExpr represents a binary operator expression.
type BinaryExpr struct {
	Op    string
	Left  Expr
	Right Expr
}

func (*BinaryExpr) exprNode() {}

// TernaryExpr represents cond ? thenExpr : elseExpr.
type TernaryExpr struct {
	Cond Expr
	Then Expr
	Else Expr
}

func (*TernaryExpr) exprNode() {}

// MemberExpr represents target.field.
type MemberExpr struct {
	Target Expr
	Field  string
}

func (*MemberExpr) exprNode() {}

// IndexExpr represents target[index].
type IndexExpr struct {
	Target Expr
	Index  Expr
}

func (*IndexExpr) exprNode() {}

// BindAssignExpr represents an inline $name = expr binding assignment.
type BindAssignExpr struct {
	Name  string
	Value Expr
}

func (*BindAssignExpr) exprNode() {}

// Statement represents a single parsed OpenUI Lang top-level statement.
type Statement struct {
	Name string
	Kind StmtKind
	Expr Expr
	Raw  string
}

// PrepareSource strips ]]>openui: protocol markers, extracts fenced code blocks
// per spec section 1.2, removes // and # comments outside strings, and trims.
func PrepareSource(raw string) string {
	text := stripProtocolLines(raw)
	extracted := extractFences(text)
	stripped := stripComments(extracted)
	return strings.TrimSpace(stripped)
}

func stripProtocolLines(raw string) string {
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	var out []string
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

func isStatementStartLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return false
	}
	i := 0
	if trimmed[0] == '$' {
		i = 1
	}
	if i >= len(trimmed) || !isIdentStart(trimmed[i]) {
		return false
	}
	i++
	for i < len(trimmed) && isIdentPart(trimmed[i]) {
		i++
	}
	for i < len(trimmed) && (trimmed[i] == ' ' || trimmed[i] == '\t') {
		i++
	}
	if i >= len(trimmed) || trimmed[i] != '=' {
		return false
	}
	return i+1 >= len(trimmed) || trimmed[i+1] != '='
}

func advanceDoubleQuote(line string, inDouble bool) bool {
	esc := false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if esc {
			esc = false
			continue
		}
		if inDouble && ch == '\\' {
			esc = true
			continue
		}
		if ch == '"' {
			inDouble = !inDouble
		}
	}
	return inDouble
}

func isFenceLine(line string) (tag string, inlineCode string, ok bool) {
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
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	type block struct {
		tag   string
		lines []string
	}
	var blocks []block
	var outside []string
	inBlock := false
	inDouble := false
	var cur block

	for _, ln := range lines {
		if inBlock {
			if !inDouble {
				if _, _, ok := isFenceLine(ln); ok {
					blocks = append(blocks, cur)
					cur = block{}
					inBlock = false
					continue
				}
			}
			cur.lines = append(cur.lines, ln)
			inDouble = advanceDoubleQuote(ln, inDouble)
			continue
		}
		if !inDouble {
			if tag, inline, ok := isFenceLine(ln); ok {
				inBlock = true
				cur = block{tag: strings.ToLower(tag)}
				if inline != "" {
					cur.lines = append(cur.lines, inline)
					inDouble = advanceDoubleQuote(inline, false)
				}
				continue
			}
		}
		outside = append(outside, ln)
		if inDouble || isStatementStartLine(ln) {
			inDouble = advanceDoubleQuote(ln, inDouble)
		}
	}
	if inBlock {
		blocks = append(blocks, cur)
	}

	var codeBlocks []string
	hasStatementInBlocks := false
	for _, b := range blocks {
		if b.tag == "openui-js" {
			continue
		}
		joined := strings.Join(b.lines, "\n")
		if firstCodeLineIsStatement(b.lines) {
			hasStatementInBlocks = true
		}
		codeBlocks = append(codeBlocks, joined)
	}
	if hasStatementInBlocks {
		return strings.Join(codeBlocks, "\n")
	}
	for _, ln := range outside {
		if isStatementStartLine(ln) {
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
		return isStatementStartLine(t)
	}
	return false
}

func stripComments(src string) string {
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

// SplitStatements splits prepared OpenUI source into complete top-level
// statement chunks plus an optional trailing pending chunk per spec section 1.4.
func SplitStatements(prepared string, eof bool) (completed []string, pending string) {
	if prepared == "" {
		return nil, ""
	}
	lines := strings.Split(prepared, "\n")
	var buf []string
	var bracketStack []byte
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
				if len(bracketStack) > 0 && matchingClose(bracketStack[len(bracketStack)-1]) == ch {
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
					if isIdentStart(ch) || ch == '$' || ch == '@' || (ch >= '0' && ch <= '9') {
						for i+1 < len(line) && (isIdentPart(line[i+1]) || line[i+1] == '.') {
							i++
						}
						completeTernaryOperand()
					}
				}
			}
		}
	}

	nextNonEmptyFirst := func(from int) (byte, bool) {
		for j := from; j < len(lines); j++ {
			t := strings.TrimSpace(lines[j])
			if t != "" {
				return t[0], true
			}
		}
		return 0, false
	}

	for i, ln := range lines {
		hasNewline := i < len(lines)-1
		if len(buf) == 0 && strings.TrimSpace(ln) == "" {
			continue
		}
		buf = append(buf, ln)
		updateLineState(ln)

		if !hasNewline && !eof {
			break
		}
		if quote != 0 || len(bracketStack) > 0 || ternaryOpen > 0 || ternaryAwaitColon > 0 || ternaryNeedOperand {
			continue
		}
		if !eof {
			ch, ok := nextNonEmptyFirst(i + 1)
			if !ok {
				break
			}
			if ch == '?' {
				continue
			}
		} else if i+1 < len(lines) {
			if ch, ok := nextNonEmptyFirst(i + 1); ok && ch == '?' {
				continue
			}
		}
		completed = append(completed, strings.Join(buf, "\n"))
		buf = nil
	}

	if len(buf) > 0 {
		joined := strings.Join(buf, "\n")
		if eof {
			completed = append(completed, joined)
		} else {
			pending = joined
		}
	}
	return completed, pending
}

func matchingClose(open byte) byte {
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

// ImplicitClose closes unterminated strings and open brackets in reverse order
// per spec section 4.2, returning the closed text and whether closing was needed.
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
			if len(stack) > 0 && matchingClose(stack[len(stack)-1]) == ch {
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
		b.WriteByte(matchingClose(stack[i]))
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

func lexStatement(src string) []token {
	var out []token
	n := len(src)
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
		if ch == '$' && i+1 < n && isIdentStart(src[i+1]) {
			j := i + 2
			for j < n && isIdentPart(src[j]) {
				j++
			}
			out = append(out, token{kind: tokState, lit: src[i:j]})
			prevWasValue = true
			i = j
			continue
		}
		if ch == '@' && i+1 < n && isIdentStart(src[i+1]) {
			j := i + 2
			for j < n && isIdentPart(src[j]) {
				j++
			}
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
		if isIdentStart(ch) {
			j := i + 1
			for j < n && isIdentPart(src[j]) {
				j++
			}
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
			out = append(out, token{kind: tokOp, lit: string(ch)})
			prevWasValue = false
			i++
		case '(', '[', '{', ',', '.':
			out = append(out, token{kind: tokPunct, lit: string(ch)})
			prevWasValue = false
			i++
		case ')', ']':
			out = append(out, token{kind: tokPunct, lit: string(ch)})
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
	var b strings.Builder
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

func isIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isIdentPart(b byte) bool {
	return isIdentStart(b) || (b >= '0' && b <= '9')
}

const maxParseDepth = 128

type exprParser struct {
	toks    []token
	pos     int
	depth   int
	tooDeep bool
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

// ParseStatement parses one complete (or implicitly closed) statement string.
func ParseStatement(raw string) (*Statement, bool) {
	toks := lexStatement(raw)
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
	if p.tooDeep || p.depth >= maxParseDepth {
		p.tooDeep = true
		return nil, false
	}
	p.depth++
	defer func() { p.depth-- }()
	return p.parseTernary()
}

func (p *exprParser) parseTernary() (Expr, bool) {
	if p.tooDeep || p.depth >= maxParseDepth {
		p.tooDeep = true
		return nil, false
	}
	p.depth++
	defer func() { p.depth-- }()
	cond, ok := p.parseOr()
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

func (p *exprParser) parseOr() (Expr, bool) {
	left, ok := p.parseAnd()
	if !ok {
		return nil, false
	}
	for p.matchOp("||") {
		right, ok := p.parseAnd()
		if !ok {
			return nil, false
		}
		left = &BinaryExpr{Op: "||", Left: left, Right: right}
	}
	return left, true
}

func (p *exprParser) parseAnd() (Expr, bool) {
	left, ok := p.parseEquality()
	if !ok {
		return nil, false
	}
	for p.matchOp("&&") {
		right, ok := p.parseEquality()
		if !ok {
			return nil, false
		}
		left = &BinaryExpr{Op: "&&", Left: left, Right: right}
	}
	return left, true
}

func (p *exprParser) parseEquality() (Expr, bool) {
	left, ok := p.parseComparison()
	if !ok {
		return nil, false
	}
	for {
		t := p.peek()
		if t.kind != tokOp || (t.lit != "==" && t.lit != "!=") {
			break
		}
		p.next()
		right, ok := p.parseComparison()
		if !ok {
			return nil, false
		}
		left = &BinaryExpr{Op: t.lit, Left: left, Right: right}
	}
	return left, true
}

func (p *exprParser) parseComparison() (Expr, bool) {
	left, ok := p.parseAdditive()
	if !ok {
		return nil, false
	}
	for {
		t := p.peek()
		if t.kind != tokOp || (t.lit != ">" && t.lit != "<" && t.lit != ">=" && t.lit != "<=") {
			break
		}
		p.next()
		right, ok := p.parseAdditive()
		if !ok {
			return nil, false
		}
		left = &BinaryExpr{Op: t.lit, Left: left, Right: right}
	}
	return left, true
}

func (p *exprParser) parseAdditive() (Expr, bool) {
	left, ok := p.parseMultiplicative()
	if !ok {
		return nil, false
	}
	for {
		t := p.peek()
		if t.kind != tokOp || (t.lit != "+" && t.lit != "-") {
			break
		}
		p.next()
		right, ok := p.parseMultiplicative()
		if !ok {
			return nil, false
		}
		left = &BinaryExpr{Op: t.lit, Left: left, Right: right}
	}
	return left, true
}

func (p *exprParser) parseMultiplicative() (Expr, bool) {
	left, ok := p.parseUnary()
	if !ok {
		return nil, false
	}
	for {
		t := p.peek()
		if t.kind != tokOp || (t.lit != "*" && t.lit != "/" && t.lit != "%") {
			break
		}
		p.next()
		right, ok := p.parseUnary()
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
		if p.tooDeep || p.depth >= maxParseDepth {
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
			_ = p.matchPunct("]")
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
			_ = p.matchPunct(")")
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
		if p.tooDeep || p.peek().kind == tokEOF || p.matchPunct(closer) {
			break
		}
		if p.matchPunct(",") {
			continue
		}
		arg, ok := p.parseExpr()
		if !ok {
			p.next()
			continue
		}
		args = append(args, arg)
		_ = p.matchPunct(",")
	}
	return args
}

func (p *exprParser) parseObject() *ObjectExpr {
	obj := &ObjectExpr{}
	for {
		if p.tooDeep || p.peek().kind == tokEOF || p.matchPunct("}") {
			break
		}
		if p.matchPunct(",") {
			continue
		}
		key := p.parseKeyOrField()
		if !p.matchOp(":") {
			continue
		}
		val, ok := p.parseExpr()
		if !ok {
			continue
		}
		obj.Entries = append(obj.Entries, ObjectEntry{Key: key, Value: val})
		_ = p.matchPunct(",")
	}
	return obj
}

// MergePatch merges an incremental OpenUI patch program into baseSource per
// spec section 7, deleting name = null targets and garbage-collecting statements
// unreachable from root when a root statement exists.
func MergePatch(baseSource, patchSource string) (string, []string) {
	basePrep := PrepareSource(baseSource)
	patchPrep := PrepareSource(patchSource)

	baseChunks, _ := SplitStatements(basePrep, true)
	patchChunks, _ := SplitStatements(patchPrep, true)

	type entry struct {
		name string
		raw  string
		stmt *Statement
	}
	var order []string
	byName := make(map[string]*entry)

	insert := func(raw string) {
		closed, _ := ImplicitClose(raw)
		st, ok := ParseStatement(closed)
		if !ok {
			return
		}
		if _, exists := byName[st.Name]; !exists {
			order = append(order, st.Name)
		}
		byName[st.Name] = &entry{name: st.Name, raw: strings.TrimSpace(raw), stmt: st}
	}

	for _, ch := range baseChunks {
		insert(ch)
	}
	for _, ch := range patchChunks {
		closed, _ := ImplicitClose(ch)
		st, ok := ParseStatement(closed)
		if !ok {
			continue
		}
		if lit, isLit := st.Expr.(*LiteralExpr); isLit && lit.Value == nil {
			delete(byName, st.Name)
			continue
		}
		if _, exists := byName[st.Name]; !exists {
			order = append(order, st.Name)
		}
		byName[st.Name] = &entry{name: st.Name, raw: strings.TrimSpace(ch), stmt: st}
	}

	if _, hasRoot := byName["root"]; hasRoot {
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
			for _, ref := range collectExprRefs(ent.stmt.Expr) {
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
	return strings.Join(lines, "\n"), keptNames
}

func collectExprRefs(expr Expr) []string {
	var refs []string
	var visit func(e Expr, depth int)
	visit = func(e Expr, depth int) {
		if e == nil || depth >= maxParseDepth {
			return
		}
		depth++
		switch x := e.(type) {
		case *RefExpr:
			refs = append(refs, x.Name)
		case *ArrayExpr:
			for _, el := range x.Elements {
				visit(el, depth)
			}
		case *ObjectExpr:
			for _, ent := range x.Entries {
				visit(ent.Value, depth)
			}
		case *CallExpr:
			for _, a := range x.Args {
				visit(a, depth)
			}
		case *UnaryExpr:
			visit(x.Operand, depth)
		case *BinaryExpr:
			visit(x.Left, depth)
			visit(x.Right, depth)
		case *TernaryExpr:
			visit(x.Cond, depth)
			visit(x.Then, depth)
			visit(x.Else, depth)
		case *MemberExpr:
			visit(x.Target, depth)
		case *IndexExpr:
			visit(x.Target, depth)
			visit(x.Index, depth)
		case *BindAssignExpr:
			refs = append(refs, x.Name)
			visit(x.Value, depth)
		}
	}
	visit(expr, 0)
	return refs
}

// SerializeTree serializes an evaluated component tree back into OpenUI Lang
// source text per spec section 9.2 for round-trip conformance.
func SerializeTree(root *ComponentNode, lib *LibrarySpec, stateDefaults map[string]any) string {
	if root == nil {
		return ""
	}
	var lines []string
	lines = append(lines, "root = "+serializeValue(root, lib))
	if len(stateDefaults) > 0 {
		keys := make([]string, 0, len(stateDefaults))
		for k := range stateDefaults {
			keys = append(keys, k)
		}
		sortStringsASCII(keys)
		for _, k := range keys {
			lines = append(lines, fmt.Sprintf("%s = %s", k, serializeValue(stateDefaults[k], lib)))
		}
	}
	return strings.Join(lines, "\n")
}

func serializeValue(v any, lib *LibrarySpec) string {
	return serializeValueDepth(v, lib, 0)
}

func serializeValueDepth(v any, lib *LibrarySpec, depth int) string {
	if v == nil || depth >= maxParseDepth {
		return "null"
	}
	depth++
	switch x := v.(type) {
	case *ComponentNode:
		var args []string
		if spec, ok := lib.LookupComponent(x.Type); ok {
			lastNonNull := -1
			vals := make([]any, len(spec.Props))
			for i, p := range spec.Props {
				if val, exists := x.Props[p.Name]; exists && val != nil {
					vals[i] = val
					lastNonNull = i
				} else if p.Required {
					lastNonNull = i
				}
			}
			for i := 0; i <= lastNonNull; i++ {
				args = append(args, serializeValueDepth(vals[i], lib, depth))
			}
		}
		return fmt.Sprintf("%s(%s)", x.Type, strings.Join(args, ", "))
	case BindingRef:
		return x.Var
	case *ActionPlan:
		if len(x.Actions) == 1 {
			return serializeActionStepDepth(x.Actions[0], lib, depth)
		}
		parts := make([]string, 0, len(x.Actions))
		for _, st := range x.Actions {
			parts = append(parts, serializeActionStepDepth(st, lib, depth))
		}
		return "Action([" + strings.Join(parts, ", ") + "])"
	case string:
		return strconv.Quote(x)
	case bool:
		if x {
			return "true"
		}
		return "false"
	case float64:
		return formatNumberJS(x)
	case []any:
		parts := make([]string, len(x))
		for i, el := range x {
			parts[i] = serializeValueDepth(el, lib, depth)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sortStringsASCII(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			keyText := k
			if !isValidIdentString(k) {
				keyText = strconv.Quote(k)
			}
			parts = append(parts, fmt.Sprintf("%s: %s", keyText, serializeValueDepth(x[k], lib, depth)))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	default:
		return "null"
	}
}

func serializeActionStepDepth(st ActionStep, lib *LibrarySpec, depth int) string {
	parts := make([]string, len(st.Args))
	for i, a := range st.Args {
		if i == 0 && (st.Action == "Set" || st.Action == "Reset" || st.Action == "Run") {
			if name, ok := a.(string); ok {
				parts[i] = name
				continue
			}
		}
		parts[i] = serializeValueDepth(a, lib, depth)
	}
	return fmt.Sprintf("@%s(%s)", st.Action, strings.Join(parts, ", "))
}

func isValidIdentString(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if i == 0 {
			if !(unicode.IsLetter(r) || r == '_') {
				return false
			}
		} else if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_') {
			return false
		}
	}
	return utf8.ValidString(s)
}
