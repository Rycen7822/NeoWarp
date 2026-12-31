package blueprint

import (
	"fmt"
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

const (
	maxExprLength = 4096
	maxExprDepth  = 32
	maxRegexLen   = 256
)

// ValidateCondition parses expr and verifies it is a valid side-effect-free condition.
func ValidateCondition(expr string) error {
	_, err := parseExpr(expr)
	return err
}

// EvalCondition evaluates a side-effect-free boolean condition expression against env.
func EvalCondition(expr string, env map[string]any) (bool, error) {
	node, err := parseExpr(expr)
	if err != nil {
		return false, err
	}
	val, err := node.eval(env)
	if err != nil {
		return false, err
	}
	return isTruthy(val), nil
}

type tokKind int

const (
	tokEOF tokKind = iota
	tokIdent
	tokString
	tokNumber
	tokBool
	tokNull
	tokLParen
	tokRParen
	tokLBracket
	tokRBracket
	tokComma
	tokAnd
	tokOr
	tokNot
	tokEq
	tokNeq
	tokLt
	tokLte
	tokGt
	tokGte
	tokIn
	tokContains
	tokMatches
)

type token struct {
	kind tokKind
	text string
	pos  int
}

func tokenizeExpr(src string) ([]token, error) {
	if len(src) > maxExprLength {
		return nil, fmt.Errorf("expression exceeds max length %d", maxExprLength)
	}
	var out []token
	i := 0
	n := len(src)
	for i < n {
		c := src[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			i++
			continue
		}
		start := i
		switch {
		case c == '(':
			out = append(out, token{kind: tokLParen, text: "(", pos: start})
			i++
		case c == ')':
			out = append(out, token{kind: tokRParen, text: ")", pos: start})
			i++
		case c == '[':
			out = append(out, token{kind: tokLBracket, text: "[", pos: start})
			i++
		case c == ']':
			out = append(out, token{kind: tokRBracket, text: "]", pos: start})
			i++
		case c == ',':
			out = append(out, token{kind: tokComma, text: ",", pos: start})
			i++
		case c == '&' && i+1 < n && src[i+1] == '&':
			out = append(out, token{kind: tokAnd, text: "&&", pos: start})
			i += 2
		case c == '|' && i+1 < n && src[i+1] == '|':
			out = append(out, token{kind: tokOr, text: "||", pos: start})
			i += 2
		case c == '!' && i+1 < n && src[i+1] == '=':
			out = append(out, token{kind: tokNeq, text: "!=", pos: start})
			i += 2
		case c == '!':
			out = append(out, token{kind: tokNot, text: "!", pos: start})
			i++
		case c == '=' && i+1 < n && src[i+1] == '=':
			out = append(out, token{kind: tokEq, text: "==", pos: start})
			i += 2
		case c == '=':
			out = append(out, token{kind: tokEq, text: "=", pos: start})
			i++
		case c == '<' && i+1 < n && src[i+1] == '=':
			out = append(out, token{kind: tokLte, text: "<=", pos: start})
			i += 2
		case c == '<':
			out = append(out, token{kind: tokLt, text: "<", pos: start})
			i++
		case c == '>' && i+1 < n && src[i+1] == '=':
			out = append(out, token{kind: tokGte, text: ">=", pos: start})
			i += 2
		case c == '>':
			out = append(out, token{kind: tokGt, text: ">", pos: start})
			i++
		case c == '\'' || c == '"':
			quote := c
			i++
			var sb strings.Builder
			closed := false
			for i < n {
				ch := src[i]
				if ch == '\\' && i+1 < n {
					i++
					switch src[i] {
					case 'n':
						sb.WriteByte('\n')
					case 'r':
						sb.WriteByte('\r')
					case 't':
						sb.WriteByte('\t')
					default:
						sb.WriteByte(src[i])
					}
					i++
					continue
				}
				if ch == quote {
					closed = true
					i++
					break
				}
				sb.WriteByte(ch)
				i++
			}
			if !closed {
				return nil, fmt.Errorf("unterminated string literal at offset %d", start)
			}
			out = append(out, token{kind: tokString, text: sb.String(), pos: start})
		case c == '-' && i+1 < n && isDigit(src[i+1]):
			i++
			for i < n && (isDigit(src[i]) || src[i] == '.') {
				i++
			}
			out = append(out, token{kind: tokNumber, text: src[start:i], pos: start})
		case isDigit(c):
			for i < n && (isDigit(src[i]) || src[i] == '.') {
				i++
			}
			out = append(out, token{kind: tokNumber, text: src[start:i], pos: start})
		case isIdentStart(c):
			for i < n && isIdentPart(src[i]) {
				i++
			}
			word := src[start:i]
			switch word {
			case "true", "false":
				out = append(out, token{kind: tokBool, text: word, pos: start})
			case "null", "nil":
				out = append(out, token{kind: tokNull, text: word, pos: start})
			case "in":
				out = append(out, token{kind: tokIn, text: word, pos: start})
			case "contains":
				out = append(out, token{kind: tokContains, text: word, pos: start})
			case "matches":
				out = append(out, token{kind: tokMatches, text: word, pos: start})
			default:
				out = append(out, token{kind: tokIdent, text: word, pos: start})
			}
		default:
			return nil, fmt.Errorf("unexpected character %q at offset %d", c, start)
		}
	}
	out = append(out, token{kind: tokEOF, pos: n})
	return out, nil
}

func isDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func isIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isIdentPart(b byte) bool {
	return isIdentStart(b) || isDigit(b) || b == '.' || b == '-'
}

type exprNode interface {
	eval(env map[string]any) (any, error)
}

type literalNode struct{ val any }

func (n literalNode) eval(_ map[string]any) (any, error) { return n.val, nil }

type listNode struct{ items []exprNode }

func (n listNode) eval(env map[string]any) (any, error) {
	res := make([]any, 0, len(n.items))
	for _, it := range n.items {
		v, err := it.eval(env)
		if err != nil {
			return nil, err
		}
		res = append(res, v)
	}
	return res, nil
}

type identNode struct{ path []string }

func (n identNode) eval(env map[string]any) (any, error) {
	return lookupPath(env, n.path), nil
}

type notNode struct{ x exprNode }

func (n notNode) eval(env map[string]any) (any, error) {
	v, err := n.x.eval(env)
	if err != nil {
		return nil, err
	}
	return !isTruthy(v), nil
}

type binaryNode struct {
	op    tokKind
	left  exprNode
	right exprNode
	re    *regexp.Regexp
}

func (n binaryNode) eval(env map[string]any) (any, error) {
	if n.op == tokAnd {
		lv, err := n.left.eval(env)
		if err != nil {
			return nil, err
		}
		if !isTruthy(lv) {
			return false, nil
		}
		rv, err := n.right.eval(env)
		if err != nil {
			return nil, err
		}
		return isTruthy(rv), nil
	}
	if n.op == tokOr {
		lv, err := n.left.eval(env)
		if err != nil {
			return nil, err
		}
		if isTruthy(lv) {
			return true, nil
		}
		rv, err := n.right.eval(env)
		if err != nil {
			return nil, err
		}
		return isTruthy(rv), nil
	}

	lv, err := n.left.eval(env)
	if err != nil {
		return nil, err
	}
	rv, err := n.right.eval(env)
	if err != nil {
		return nil, err
	}

	switch n.op {
	case tokEq:
		return valuesEqual(lv, rv), nil
	case tokNeq:
		return !valuesEqual(lv, rv), nil
	case tokLt, tokLte, tokGt, tokGte:
		return compareValues(n.op, lv, rv), nil
	case tokIn:
		return valueInCollection(lv, rv), nil
	case tokContains:
		return collectionContains(lv, rv), nil
	case tokMatches:
		return valueMatches(lv, rv, n.re)
	default:
		return nil, fmt.Errorf("unsupported operator")
	}
}

type exprParser struct {
	tokens []token
	pos    int
	depth  int
}

func parseExpr(src string) (exprNode, error) {
	trimmed := strings.TrimSpace(src)
	if trimmed == "" {
		return nil, fmt.Errorf("empty condition expression")
	}
	toks, err := tokenizeExpr(trimmed)
	if err != nil {
		return nil, err
	}
	p := &exprParser{tokens: toks}
	node, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	if p.peek().kind != tokEOF {
		return nil, fmt.Errorf("unexpected token %q at offset %d", p.peek().text, p.peek().pos)
	}
	return node, nil
}

func (p *exprParser) peek() token {
	return p.tokens[p.pos]
}

func (p *exprParser) next() token {
	t := p.tokens[p.pos]
	if t.kind != tokEOF {
		p.pos++
	}
	return t
}

func (p *exprParser) enter() error {
	p.depth++
	if p.depth > maxExprDepth {
		return fmt.Errorf("expression exceeds max nesting depth %d", maxExprDepth)
	}
	return nil
}

func (p *exprParser) leave() {
	p.depth--
}

func (p *exprParser) parseOr() (exprNode, error) {
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == tokOr {
		p.next()
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		left = binaryNode{op: tokOr, left: left, right: right}
	}
	return left, nil
}

func (p *exprParser) parseAnd() (exprNode, error) {
	left, err := p.parseUnary()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == tokAnd {
		p.next()
		right, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		left = binaryNode{op: tokAnd, left: left, right: right}
	}
	return left, nil
}

func (p *exprParser) parseUnary() (exprNode, error) {
	if p.peek().kind == tokNot {
		if err := p.enter(); err != nil {
			return nil, err
		}
		defer p.leave()
		p.next()
		sub, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return notNode{x: sub}, nil
	}
	return p.parseComparison()
}

func (p *exprParser) parseComparison() (exprNode, error) {
	left, err := p.parsePrimary()
	if err != nil {
		return nil, err
	}
	switch p.peek().kind {
	case tokEq, tokNeq, tokLt, tokLte, tokGt, tokGte, tokIn, tokContains, tokMatches:
		op := p.next().kind
		right, err := p.parsePrimary()
		if err != nil {
			return nil, err
		}
		var compiled *regexp.Regexp
		if op == tokMatches {
			if lit, ok := right.(literalNode); ok {
				if pat, ok := lit.val.(string); ok {
					re, err := compileBoundedRegex(pat)
					if err != nil {
						return nil, err
					}
					compiled = re
				}
			}
		}
		return binaryNode{op: op, left: left, right: right, re: compiled}, nil
	default:
		return left, nil
	}
}

func (p *exprParser) parsePrimary() (exprNode, error) {
	t := p.peek()
	switch t.kind {
	case tokLParen:
		if err := p.enter(); err != nil {
			return nil, err
		}
		defer p.leave()
		p.next()
		node, err := p.parseOr()
		if err != nil {
			return nil, err
		}
		if p.peek().kind != tokRParen {
			return nil, fmt.Errorf("expected ')' at offset %d", p.peek().pos)
		}
		p.next()
		return node, nil
	case tokLBracket:
		if err := p.enter(); err != nil {
			return nil, err
		}
		defer p.leave()
		p.next()
		var items []exprNode
		if p.peek().kind != tokRBracket {
			for {
				it, err := p.parsePrimary()
				if err != nil {
					return nil, err
				}
				items = append(items, it)
				if p.peek().kind != tokComma {
					break
				}
				p.next()
			}
		}
		if p.peek().kind != tokRBracket {
			return nil, fmt.Errorf("expected ']' at offset %d", p.peek().pos)
		}
		p.next()
		return listNode{items: items}, nil
	case tokString:
		p.next()
		return literalNode{val: t.text}, nil
	case tokNumber:
		p.next()
		f, err := strconv.ParseFloat(t.text, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, fmt.Errorf("invalid number %q at offset %d", t.text, t.pos)
		}
		return literalNode{val: f}, nil
	case tokBool:
		p.next()
		return literalNode{val: t.text == "true"}, nil
	case tokNull:
		p.next()
		return literalNode{val: nil}, nil
	case tokIdent:
		p.next()
		if p.peek().kind == tokLParen {
			return nil, fmt.Errorf("function calls are forbidden in condition expressions (%q)", t.text)
		}
		parts := strings.Split(t.text, ".")
		for _, seg := range parts {
			if seg == "" {
				return nil, fmt.Errorf("invalid identifier %q at offset %d", t.text, t.pos)
			}
		}
		return identNode{path: parts}, nil
	default:
		return nil, fmt.Errorf("unexpected token %q at offset %d", t.text, t.pos)
	}
}

func lookupPath(env map[string]any, parts []string) any {
	if len(parts) == 0 || env == nil {
		return nil
	}
	if len(parts) == 1 {
		if v, ok := env[parts[0]]; ok {
			return v
		}
		if ctxMap, ok := env["context"].(map[string]any); ok {
			return ctxMap[parts[0]]
		}
		return nil
	}
	var cur any = env
	for _, seg := range parts {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		val, exists := m[seg]
		if !exists {
			return nil
		}
		cur = val
	}
	return cur
}

func isTruthy(v any) bool {
	if v == nil {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		s := strings.TrimSpace(strings.ToLower(x))
		return s != "" && s != "false" && s != "0"
	case int:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0 && !math.IsNaN(x)
	default:
		rv := reflect.ValueOf(v)
		switch rv.Kind() {
		case reflect.Slice, reflect.Array, reflect.Map:
			return rv.Len() > 0
		default:
			return true
		}
	}
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int32:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint:
		return float64(x), true
	case uint64:
		return float64(x), true
	case float32:
		return float64(x), true
	case float64:
		return x, true
	case string:
		if strings.TrimSpace(x) == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func valuesEqual(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if ab, ok := a.(bool); ok {
		if bb, ok := b.(bool); ok {
			return ab == bb
		}
		if bs, ok := b.(string); ok {
			return strconv.FormatBool(ab) == strings.ToLower(strings.TrimSpace(bs))
		}
		return false
	}
	if bb, ok := b.(bool); ok {
		if as, ok := a.(string); ok {
			return strconv.FormatBool(bb) == strings.ToLower(strings.TrimSpace(as))
		}
		return false
	}
	if af, aok := toFloat(a); aok {
		if bf, bok := toFloat(b); bok {
			return af == bf
		}
	}
	if as, ok := a.(string); ok {
		if bs, ok := b.(string); ok {
			return as == bs
		}
	}
	return reflect.DeepEqual(a, b)
}

func compareValues(op tokKind, a, b any) bool {
	if af, aok := toFloat(a); aok {
		if bf, bok := toFloat(b); bok {
			switch op {
			case tokLt:
				return af < bf
			case tokLte:
				return af <= bf
			case tokGt:
				return af > bf
			case tokGte:
				return af >= bf
			}
		}
	}
	as, aok := a.(string)
	bs, bok := b.(string)
	if aok && bok {
		switch op {
		case tokLt:
			return as < bs
		case tokLte:
			return as <= bs
		case tokGt:
			return as > bs
		case tokGte:
			return as >= bs
		}
	}
	return false
}

func valueInCollection(needle, container any) bool {
	if container == nil {
		return false
	}
	if s, ok := container.(string); ok {
		ns, nok := needle.(string)
		return nok && strings.Contains(s, ns)
	}
	rv := reflect.ValueOf(container)
	if rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array {
		for i := range rv.Len() {
			if valuesEqual(needle, rv.Index(i).Interface()) {
				return true
			}
		}
	}
	if rv.Kind() == reflect.Map {
		if ns, ok := needle.(string); ok {
			return rv.MapIndex(reflect.ValueOf(ns)).IsValid()
		}
	}
	return false
}

func collectionContains(container, needle any) bool {
	if container == nil || needle == nil {
		return false
	}
	if s, ok := container.(string); ok {
		ns, nok := needle.(string)
		if !nok {
			ns = fmt.Sprint(needle)
		}
		return strings.Contains(s, ns)
	}
	return valueInCollection(needle, container)
}

func valueMatches(left, right any, precompiled *regexp.Regexp) (bool, error) {
	if left == nil {
		return false, nil
	}
	ls, ok := left.(string)
	if !ok {
		ls = fmt.Sprint(left)
	}
	if precompiled != nil {
		return precompiled.MatchString(ls), nil
	}
	pat, ok := right.(string)
	if !ok {
		return false, fmt.Errorf("matches right-hand side must be a string pattern")
	}
	re, err := compileBoundedRegex(pat)
	if err != nil {
		return false, err
	}
	return re.MatchString(ls), nil
}

func compileBoundedRegex(pat string) (*regexp.Regexp, error) {
	if len(pat) > maxRegexLen {
		return nil, fmt.Errorf("regex pattern exceeds max length %d", maxRegexLen)
	}
	for _, r := range pat {
		if unicode.IsControl(r) && r != '\t' {
			return nil, fmt.Errorf("regex pattern contains control character")
		}
	}
	return regexp.Compile(pat)
}
