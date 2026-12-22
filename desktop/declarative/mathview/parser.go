package mathview

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxTeXBytes bounds raw TeX input length to 16 KiB.
	MaxTeXBytes = 16 << 10
	// MaxNestingDepth bounds recursive group, delimiter, fraction, and
	// environment nesting depth.
	MaxNestingDepth = 32
)

// ParseErrorCode classifies deterministic TeX parse failures.
type ParseErrorCode string

const (
	ErrCodeEmpty          ParseErrorCode = "empty"
	ErrCodeInputTooLarge  ParseErrorCode = "input_too_large"
	ErrCodeNestingTooDeep ParseErrorCode = "nesting_too_deep"
	ErrCodeUnclosedGroup  ParseErrorCode = "unclosed_group"
	ErrCodeUnexpectedTok  ParseErrorCode = "unexpected_token"
	ErrCodeMissingArg     ParseErrorCode = "missing_argument"
	ErrCodeUnmatchedDelim ParseErrorCode = "unmatched_delimiter"
	ErrCodeUnclosedEnv    ParseErrorCode = "unclosed_environment"
	ErrCodeUnknownEnv     ParseErrorCode = "unknown_environment"
)

// ParseError reports a structured TeX syntax or resource-limit failure.
type ParseError struct {
	Code    ParseErrorCode
	Pos     int
	Message string
}

func (e *ParseError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("mathview parse error (%s at %d): %s", e.Code, e.Pos, e.Message)
}

// LimitsMode controls whether big-operator scripts stack above/below or sit on
// the side.
type LimitsMode uint8

const (
	LimitsAuto LimitsMode = iota
	LimitsDisplay
	LimitsNoLimits
)

// FracStyle forces display or compact fraction layout when requested by
// \dfrac or \tfrac.
type FracStyle uint8

const (
	FracStyleAuto FracStyle = iota
	FracStyleDisplay
	FracStyleText
)

// StyleLevelOverride represents explicit TeX math style switches.
type StyleLevelOverride uint8

const (
	StyleLevelAuto StyleLevelOverride = iota
	StyleLevelDisplay
	StyleLevelText
	StyleLevelScript
	StyleLevelScriptScript
)

// Node is an immutable AST node produced by Parse.
type Node interface {
	mathNode()
}

// RowNode groups a horizontal sequence of math nodes.
type RowNode struct {
	Items []Node
}

// AtomNode represents a single symbol, identifier, number, or text run.
type AtomNode struct {
	Text      string
	Class     AtomClass
	Style     MathStyle
	IsIdent   bool
	IsNumeric bool
	IsGreek   bool
	IsUpper   bool
}

// BigOpNode represents a large operator (\sum, \int, \lim, \operatorname*).
type BigOpNode struct {
	Info BigOpInfo
}

// ScriptNode attaches optional subscript and superscript nodes to a base atom.
type ScriptNode struct {
	Base   Node
	Sub    Node
	Sup    Node
	Limits LimitsMode
}

// FracNode represents a fraction or binomial stack.
type FracNode struct {
	Num    Node
	Den    Node
	HasBar bool
	Style  FracStyle
}

// SqrtNode represents a square or n-th root radical.
type SqrtNode struct {
	Index Node
	Body  Node
}

// DelimNode wraps a body inside extensible \left ... \right delimiters.
type DelimNode struct {
	Left   DelimKind
	Right  DelimKind
	Body   Node
	Mids   []DelimKind
	Parts  []Node
	FixedH float32
}

// AccentNode applies a vector accent, over/under line, brace, box, or cancel
// stroke to Body.
type AccentNode struct {
	Kind AccentKind
	Body Node
}

// OverUnderNode stacks optional Over and Under annotations around Base.
type OverUnderNode struct {
	Base  Node
	Over  Node
	Under Node
}

// SpaceNode inserts explicit horizontal glue measured in em units.
type SpaceNode struct {
	Em float32
}

// PhantomNode occupies the exact box dimensions of Body without painting.
type PhantomNode struct {
	Body Node
}

// StyleNode applies a font style transform or math style level to Body.
type StyleNode struct {
	Font  MathStyle
	Level StyleLevelOverride
	Body  Node
}

// ColorNode applies a semantic color token name to Body.
type ColorNode struct {
	Name string
	Body Node
}

// EnvNode represents a matrix, cases, aligned, gather, or array environment.
type EnvNode struct {
	Name      string
	Left      DelimKind
	Right     DelimKind
	ColAligns []byte
	ColRules  []bool
	Rows      [][]Node
	RowRules  []bool
	Compact   bool
	Display   bool
}

func (*RowNode) mathNode()       {}
func (*AtomNode) mathNode()      {}
func (*BigOpNode) mathNode()     {}
func (*ScriptNode) mathNode()    {}
func (*FracNode) mathNode()      {}
func (*SqrtNode) mathNode()      {}
func (*DelimNode) mathNode()     {}
func (*AccentNode) mathNode()    {}
func (*OverUnderNode) mathNode() {}
func (*SpaceNode) mathNode()     {}
func (*PhantomNode) mathNode()   {}
func (*StyleNode) mathNode()     {}
func (*ColorNode) mathNode()     {}
func (*EnvNode) mathNode()       {}

type texParser struct {
	src   string
	pos   int
	depth int
}

type envSpec struct {
	left    DelimKind
	right   DelimKind
	align   byte
	altRL   bool
	compact bool
	display bool
	array   bool
}

var envSpecs = map[string]envSpec{
	"matrix":      {left: DelimNone, right: DelimNone, align: 'c'},
	"pmatrix":     {left: DelimLParen, right: DelimRParen, align: 'c'},
	"bmatrix":     {left: DelimLBracket, right: DelimRBracket, align: 'c'},
	"Bmatrix":     {left: DelimLBrace, right: DelimRBrace, align: 'c'},
	"vmatrix":     {left: DelimPipe, right: DelimPipe, align: 'c'},
	"Vmatrix":     {left: DelimDoublePipe, right: DelimDoublePipe, align: 'c'},
	"smallmatrix": {left: DelimNone, right: DelimNone, align: 'c', compact: true},
	"cases":       {left: DelimLBrace, right: DelimEmpty, align: 'l'},
	"dcases":      {left: DelimLBrace, right: DelimEmpty, align: 'l', display: true},
	"aligned":     {left: DelimNone, right: DelimNone, altRL: true, display: true},
	"align":       {left: DelimNone, right: DelimNone, altRL: true, display: true},
	"align*":      {left: DelimNone, right: DelimNone, altRL: true, display: true},
	"split":       {left: DelimNone, right: DelimNone, altRL: true, display: true},
	"flalign":     {left: DelimNone, right: DelimNone, altRL: true, display: true},
	"flalign*":    {left: DelimNone, right: DelimNone, altRL: true, display: true},
	"gather":      {left: DelimNone, right: DelimNone, align: 'c', display: true},
	"gather*":     {left: DelimNone, right: DelimNone, align: 'c', display: true},
	"gathered":    {left: DelimNone, right: DelimNone, align: 'c', display: true},
	"multline":    {left: DelimNone, right: DelimNone, align: 'c', display: true},
	"multline*":   {left: DelimNone, right: DelimNone, align: 'c', display: true},
	"array":       {left: DelimNone, right: DelimNone, align: 'c', array: true},
}

var manualDelimScale = map[string]float32{
	"big":   1.25,
	"bigl":  1.25,
	"bigr":  1.25,
	"bigm":  1.25,
	"Big":   1.75,
	"Bigl":  1.75,
	"Bigr":  1.75,
	"Bigm":  1.75,
	"bigg":  2.25,
	"biggl": 2.25,
	"biggr": 2.25,
	"biggm": 2.25,
	"Bigg":  2.85,
	"Biggl": 2.85,
	"Biggr": 2.85,
	"Biggm": 2.85,
}

// Parse parses a LaTeX math expression into an immutable AST, enforcing
// MaxTeXBytes and MaxNestingDepth without panicking on malformed or streaming
// TeX.
func Parse(tex string) (Node, error) {
	if len(tex) > MaxTeXBytes {
		return nil, &ParseError{
			Code:    ErrCodeInputTooLarge,
			Pos:     MaxTeXBytes,
			Message: fmt.Sprintf("TeX input exceeds %d bytes", MaxTeXBytes),
		}
	}
	if strings.TrimSpace(tex) == "" {
		return nil, &ParseError{
			Code:    ErrCodeEmpty,
			Pos:     0,
			Message: "empty math expression",
		}
	}
	p := &texParser{src: tex}
	node, stopTok, err := p.parseSequence(stopEOF)
	if err != nil {
		return nil, err
	}
	if stopTok != "" {
		return nil, &ParseError{
			Code:    ErrCodeUnexpectedTok,
			Pos:     p.pos,
			Message: fmt.Sprintf("unexpected %s at top level", stopTok),
		}
	}
	return node, nil
}

type stopMask uint8

const (
	stopEOF   stopMask = 0
	stopBrace stopMask = 1 << iota
	stopRight
	stopEnv
	stopBracket
)

func (p *texParser) enter() error {
	p.depth++
	if p.depth > MaxNestingDepth {
		return &ParseError{
			Code:    ErrCodeNestingTooDeep,
			Pos:     p.pos,
			Message: fmt.Sprintf("nesting depth exceeds %d", MaxNestingDepth),
		}
	}
	return nil
}

func (p *texParser) leave() {
	if p.depth > 0 {
		p.depth--
	}
}

func (p *texParser) skipSpaceAndComments() {
	for p.pos < len(p.src) {
		ch := p.src[p.pos]
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			p.pos++
			continue
		}
		if ch == '%' {
			for p.pos < len(p.src) && p.src[p.pos] != '\n' {
				p.pos++
			}
			continue
		}
		break
	}
}

func (p *texParser) peekCommand() (string, int) {
	if p.pos >= len(p.src) || p.src[p.pos] != '\\' {
		return "", p.pos
	}
	start := p.pos + 1
	if start >= len(p.src) {
		return "", start
	}
	b := p.src[start]
	if isASCIILetter(b) {
		end := start + 1
		for end < len(p.src) && isASCIILetter(p.src[end]) {
			end++
		}
		return p.src[start:end], end
	}
	_, w := utf8.DecodeRuneInString(p.src[start:])
	return p.src[start : start+w], start + w
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func (p *texParser) parseSequence(mask stopMask) (Node, string, error) {
	var items []Node
	var infixKind string
	var leftItems []Node

	for {
		p.skipSpaceAndComments()
		if p.pos >= len(p.src) {
			if mask&stopBrace != 0 {
				return nil, "", &ParseError{
					Code:    ErrCodeUnclosedGroup,
					Pos:     p.pos,
					Message: "unclosed '{' group",
				}
			}
			if mask&stopBracket != 0 {
				return nil, "", &ParseError{
					Code:    ErrCodeUnclosedGroup,
					Pos:     p.pos,
					Message: "unclosed '[' optional argument",
				}
			}
			if mask&stopRight != 0 {
				return nil, "", &ParseError{
					Code:    ErrCodeUnmatchedDelim,
					Pos:     p.pos,
					Message: "missing \\right delimiter",
				}
			}
			if mask&stopEnv != 0 {
				return nil, "", &ParseError{
					Code:    ErrCodeUnclosedEnv,
					Pos:     p.pos,
					Message: "missing \\end environment",
				}
			}
			return buildRowOrInfix(leftItems, items, infixKind), "", nil
		}

		ch := p.src[p.pos]
		if ch == '}' {
			if mask&stopBrace != 0 {
				p.pos++
				return buildRowOrInfix(leftItems, items, infixKind), "}", nil
			}
			return nil, "", &ParseError{
				Code:    ErrCodeUnclosedGroup,
				Pos:     p.pos,
				Message: "unexpected closing '}'",
			}
		}
		if ch == ']' && mask&stopBracket != 0 {
			p.pos++
			return buildRowOrInfix(leftItems, items, infixKind), "]", nil
		}
		if ch == '&' && mask&stopEnv != 0 {
			p.pos++
			return buildRowOrInfix(leftItems, items, infixKind), "&", nil
		}

		if ch == '\\' {
			cmd, nextPos := p.peekCommand()
			if cmd == "" {
				return nil, "", &ParseError{
					Code:    ErrCodeUnexpectedTok,
					Pos:     p.pos,
					Message: "trailing backslash",
				}
			}
			if cmd == "right" {
				if mask&stopRight != 0 {
					return buildRowOrInfix(leftItems, items, infixKind), "\\right", nil
				}
				return nil, "", &ParseError{
					Code:    ErrCodeUnmatchedDelim,
					Pos:     p.pos,
					Message: "unexpected \\right without matching \\left",
				}
			}
			if cmd == "middle" && mask&stopRight != 0 {
				return buildRowOrInfix(leftItems, items, infixKind), "\\middle", nil
			}
			if cmd == "end" {
				if mask&stopEnv != 0 {
					return buildRowOrInfix(leftItems, items, infixKind), "\\end", nil
				}
				return nil, "", &ParseError{
					Code:    ErrCodeUnclosedEnv,
					Pos:     p.pos,
					Message: "unexpected \\end without matching \\begin",
				}
			}
			if (cmd == "\\" || cmd == "cr") && mask&stopEnv != 0 {
				p.pos = nextPos
				p.skipOptionalRowBreakArgs()
				return buildRowOrInfix(leftItems, items, infixKind), "\\\\", nil
			}
			if cmd == "hline" && mask&stopEnv != 0 {
				p.pos = nextPos
				if len(items) == 0 {
					return buildRowOrInfix(leftItems, items, infixKind), "\\hline", nil
				}
				continue
			}
			if cmd == "over" || cmd == "choose" || cmd == "atop" {
				if infixKind != "" {
					return nil, "", &ParseError{
						Code:    ErrCodeUnexpectedTok,
						Pos:     p.pos,
						Message: fmt.Sprintf("duplicate infix operator \\%s", cmd),
					}
				}
				p.pos = nextPos
				infixKind = cmd
				leftItems = items
				items = nil
				continue
			}
			if cmd == "color" {
				p.pos = nextPos
				colorName, err := p.parsePlainArg()
				if err != nil {
					return nil, "", err
				}
				if err := p.enter(); err != nil {
					return nil, "", err
				}
				rest, stopTok, err := p.parseSequence(mask)
				p.leave()
				if err != nil {
					return nil, "", err
				}
				items = append(items, &ColorNode{Name: colorName, Body: rest})
				return buildRowOrInfix(leftItems, items, infixKind), stopTok, nil
			}
			if level, ok := parseStyleLevelSwitch(cmd); ok {
				p.pos = nextPos
				if err := p.enter(); err != nil {
					return nil, "", err
				}
				rest, stopTok, err := p.parseSequence(mask)
				p.leave()
				if err != nil {
					return nil, "", err
				}
				items = append(items, &StyleNode{Level: level, Body: rest})
				return buildRowOrInfix(leftItems, items, infixKind), stopTok, nil
			}
		}

		atom, err := p.parseAtomWithScripts()
		if err != nil {
			return nil, "", err
		}
		if atom != nil {
			items = append(items, atom)
		}
	}
}

func buildRowOrInfix(leftItems, items []Node, infixKind string) Node {
	if infixKind == "" {
		return collapseRow(items)
	}
	num := collapseRow(leftItems)
	den := collapseRow(items)
	switch infixKind {
	case "over":
		return &FracNode{Num: num, Den: den, HasBar: true}
	case "choose":
		return &DelimNode{
			Left:  DelimLParen,
			Right: DelimRParen,
			Body:  &FracNode{Num: num, Den: den, HasBar: false},
		}
	default:
		return &FracNode{Num: num, Den: den, HasBar: false}
	}
}

func collapseRow(items []Node) Node {
	if len(items) == 1 {
		return items[0]
	}
	return &RowNode{Items: items}
}

func parseStyleLevelSwitch(cmd string) (StyleLevelOverride, bool) {
	switch cmd {
	case "displaystyle":
		return StyleLevelDisplay, true
	case "textstyle":
		return StyleLevelText, true
	case "scriptstyle":
		return StyleLevelScript, true
	case "scriptscriptstyle":
		return StyleLevelScriptScript, true
	default:
		return StyleLevelAuto, false
	}
}

func (p *texParser) skipOptionalRowBreakArgs() {
	if p.pos < len(p.src) && p.src[p.pos] == '*' {
		p.pos++
	}
	p.skipSpaceAndComments()
	if p.pos < len(p.src) && p.src[p.pos] == '[' {
		end := strings.IndexByte(p.src[p.pos:], ']')
		if end > 0 && end < 24 {
			p.pos += end + 1
		}
	}
}

func (p *texParser) parseAtomWithScripts() (Node, error) {
	p.skipSpaceAndComments()
	if p.pos >= len(p.src) {
		return nil, nil
	}
	var base Node
	var err error
	if p.src[p.pos] == '_' || p.src[p.pos] == '^' {
		base = &RowNode{}
	} else {
		base, err = p.parseBaseAtom()
		if err != nil {
			return nil, err
		}
	}

	var sub Node
	var sup Node
	limits := LimitsAuto
	var primes strings.Builder

	for {
		p.skipSpaceAndComments()
		if p.pos >= len(p.src) {
			break
		}
		if p.src[p.pos] == '\\' {
			cmd, nextPos := p.peekCommand()
			if cmd == "limits" {
				p.pos = nextPos
				limits = LimitsDisplay
				continue
			}
			if cmd == "nolimits" {
				p.pos = nextPos
				limits = LimitsNoLimits
				continue
			}
		}
		if p.src[p.pos] == '\'' {
			for p.pos < len(p.src) && p.src[p.pos] == '\'' {
				primes.WriteRune('′')
				p.pos++
			}
			continue
		}
		if p.src[p.pos] == '_' {
			if sub != nil {
				return nil, &ParseError{
					Code:    ErrCodeUnexpectedTok,
					Pos:     p.pos,
					Message: "double subscript",
				}
			}
			p.pos++
			if err := p.enter(); err != nil {
				return nil, err
			}
			arg, err := p.parseRequiredArg()
			p.leave()
			if err != nil {
				return nil, err
			}
			sub = arg
			continue
		}
		if p.src[p.pos] == '^' {
			if sup != nil {
				return nil, &ParseError{
					Code:    ErrCodeUnexpectedTok,
					Pos:     p.pos,
					Message: "double superscript",
				}
			}
			p.pos++
			if err := p.enter(); err != nil {
				return nil, err
			}
			arg, err := p.parseRequiredArg()
			p.leave()
			if err != nil {
				return nil, err
			}
			sup = arg
			continue
		}
		break
	}

	if primes.Len() > 0 {
		primeAtom := &AtomNode{Text: primes.String(), Class: AtomOrd}
		if sup == nil {
			sup = primeAtom
		} else {
			sup = &RowNode{Items: []Node{primeAtom, sup}}
		}
	}

	if sub == nil && sup == nil && limits == LimitsAuto {
		return base, nil
	}
	return &ScriptNode{
		Base:   base,
		Sub:    sub,
		Sup:    sup,
		Limits: limits,
	}, nil
}

func (p *texParser) parseBaseAtom() (Node, error) {
	p.skipSpaceAndComments()
	if p.pos >= len(p.src) {
		return nil, nil
	}
	ch := p.src[p.pos]
	if ch == '{' {
		p.pos++
		if err := p.enter(); err != nil {
			return nil, err
		}
		inner, _, err := p.parseSequence(stopBrace)
		p.leave()
		return inner, err
	}
	if ch == '~' {
		p.pos++
		return &SpaceNode{Em: 6.0 / 18.0}, nil
	}
	if ch == '\\' {
		return p.parseCommand()
	}
	return p.parseLiteralAtom()
}

func (p *texParser) parseRequiredArg() (Node, error) {
	p.skipSpaceAndComments()
	if p.pos >= len(p.src) {
		return nil, &ParseError{
			Code:    ErrCodeMissingArg,
			Pos:     p.pos,
			Message: "expected argument before end of input",
		}
	}
	ch := p.src[p.pos]
	if ch == '}' || ch == '&' || ch == '^' || ch == '_' {
		return nil, &ParseError{
			Code:    ErrCodeMissingArg,
			Pos:     p.pos,
			Message: fmt.Sprintf("missing argument before %q", string(ch)),
		}
	}
	if ch == '{' {
		p.pos++
		inner, _, err := p.parseSequence(stopBrace)
		return inner, err
	}
	if ch == '\\' {
		return p.parseCommand()
	}
	return p.parseSingleLiteralArg()
}

func (p *texParser) parseSingleLiteralArg() (Node, error) {
	r, w := utf8.DecodeRuneInString(p.src[p.pos:])
	if r == utf8.RuneError && w == 1 {
		return nil, &ParseError{
			Code:    ErrCodeUnexpectedTok,
			Pos:     p.pos,
			Message: "invalid UTF-8 byte",
		}
	}
	p.pos += w
	return classifyRuneAtom(r), nil
}

func (p *texParser) parseLiteralAtom() (Node, error) {
	r, w := utf8.DecodeRuneInString(p.src[p.pos:])
	if r == utf8.RuneError && w == 1 {
		return nil, &ParseError{
			Code:    ErrCodeUnexpectedTok,
			Pos:     p.pos,
			Message: "invalid UTF-8 byte",
		}
	}
	if r >= '0' && r <= '9' {
		start := p.pos
		p.pos += w
		for p.pos < len(p.src) {
			c := p.src[p.pos]
			if c >= '0' && c <= '9' {
				p.pos++
				continue
			}
			if c == '.' && p.pos+1 < len(p.src) && p.src[p.pos+1] >= '0' && p.src[p.pos+1] <= '9' {
				p.pos++
				continue
			}
			break
		}
		return &AtomNode{Text: p.src[start:p.pos], Class: AtomOrd, IsNumeric: true}, nil
	}
	p.pos += w
	return classifyRuneAtom(r), nil
}

func classifyRuneAtom(r rune) *AtomNode {
	switch r {
	case '+':
		return &AtomNode{Text: "+", Class: AtomBin}
	case '-':
		return &AtomNode{Text: "−", Class: AtomBin}
	case '*':
		return &AtomNode{Text: "∗", Class: AtomBin}
	case '=', '<', '>':
		return &AtomNode{Text: string(r), Class: AtomRel}
	case ':':
		return &AtomNode{Text: ":", Class: AtomRel}
	case '(', '[':
		return &AtomNode{Text: string(r), Class: AtomOpen}
	case ')', ']':
		return &AtomNode{Text: string(r), Class: AtomClose}
	case ',', ';':
		return &AtomNode{Text: string(r), Class: AtomPunct}
	case '!', '?', '/', '|', '.':
		return &AtomNode{Text: string(r), Class: AtomOrd}
	}
	if r >= '0' && r <= '9' {
		return &AtomNode{Text: string(r), Class: AtomOrd, IsNumeric: true}
	}
	if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
		return &AtomNode{Text: string(r), Class: AtomOrd, IsIdent: true, IsUpper: r >= 'A' && r <= 'Z'}
	}
	return &AtomNode{Text: string(r), Class: AtomOrd}
}

func (p *texParser) parseCommand() (Node, error) {
	startPos := p.pos
	cmd, nextPos := p.peekCommand()
	if cmd == "" {
		return nil, &ParseError{
			Code:    ErrCodeUnexpectedTok,
			Pos:     startPos,
			Message: "trailing backslash",
		}
	}
	p.pos = nextPos

	switch cmd {
	case "frac", "dfrac", "tfrac", "cfrac":
		return p.parseFrac(cmd)
	case "binom", "dbinom", "tbinom":
		return p.parseBinom(cmd)
	case "sqrt":
		return p.parseSqrt()
	case "left":
		return p.parseLeftRight()
	case "begin":
		return p.parseEnvironment()
	case "overset", "underset", "stackrel":
		return p.parseOverUnder(cmd)
	case "textcolor":
		return p.parseTextColor()
	case "phantom", "hphantom", "vphantom":
		if err := p.enter(); err != nil {
			return nil, err
		}
		body, err := p.parseRequiredArg()
		p.leave()
		if err != nil {
			return nil, err
		}
		return &PhantomNode{Body: body}, nil
	case "not":
		return p.parseNot()
	case "pmod":
		return p.parsePMod()
	case "hspace":
		return p.parseHSpace()
	case "tag":
		return p.parseTag()
	case "newline", "\\":
		return &SpaceNode{Em: 0.5}, nil
	}

	if em, ok := spacingTable[cmd]; ok {
		return &SpaceNode{Em: em}, nil
	}
	if scale, ok := manualDelimScale[cmd]; ok {
		return p.parseManualDelim(scale)
	}
	if accent, ok := accentTable[cmd]; ok {
		if err := p.enter(); err != nil {
			return nil, err
		}
		body, err := p.parseRequiredArg()
		p.leave()
		if err != nil {
			return nil, err
		}
		return &AccentNode{Kind: accent, Body: body}, nil
	}
	if st, ok := styleCommandTable[cmd]; ok {
		return p.parseStyledArg(st)
	}
	if op, ok := bigOpTable[cmd]; ok {
		return &BigOpNode{Info: op}, nil
	}
	if sym, ok := symbolTable[cmd]; ok {
		return &AtomNode{
			Text:    sym.Glyph,
			Class:   sym.Class,
			IsGreek: sym.Greek,
			IsUpper: sym.Upper,
		}, nil
	}
	return &AtomNode{Text: "\\" + cmd, Class: AtomOrd, Style: StyleRoman}, nil
}

func (p *texParser) parseFrac(cmd string) (Node, error) {
	if err := p.enter(); err != nil {
		return nil, err
	}
	defer p.leave()
	num, err := p.parseRequiredArg()
	if err != nil {
		return nil, err
	}
	den, err := p.parseRequiredArg()
	if err != nil {
		return nil, err
	}
	fs := FracStyleAuto
	if cmd == "dfrac" || cmd == "cfrac" {
		fs = FracStyleDisplay
	} else if cmd == "tfrac" {
		fs = FracStyleText
	}
	return &FracNode{Num: num, Den: den, HasBar: true, Style: fs}, nil
}

func (p *texParser) parseBinom(cmd string) (Node, error) {
	if err := p.enter(); err != nil {
		return nil, err
	}
	defer p.leave()
	num, err := p.parseRequiredArg()
	if err != nil {
		return nil, err
	}
	den, err := p.parseRequiredArg()
	if err != nil {
		return nil, err
	}
	fs := FracStyleAuto
	if cmd == "dbinom" {
		fs = FracStyleDisplay
	} else if cmd == "tbinom" {
		fs = FracStyleText
	}
	return &DelimNode{
		Left:  DelimLParen,
		Right: DelimRParen,
		Body:  &FracNode{Num: num, Den: den, HasBar: false, Style: fs},
	}, nil
}

func (p *texParser) parseSqrt() (Node, error) {
	if err := p.enter(); err != nil {
		return nil, err
	}
	defer p.leave()
	p.skipSpaceAndComments()
	var idx Node
	if p.pos < len(p.src) && p.src[p.pos] == '[' {
		p.pos++
		var err error
		idx, _, err = p.parseSequence(stopBracket)
		if err != nil {
			return nil, err
		}
	}
	body, err := p.parseRequiredArg()
	if err != nil {
		return nil, err
	}
	return &SqrtNode{Index: idx, Body: body}, nil
}

func (p *texParser) parseDelimiter() (DelimKind, error) {
	p.skipSpaceAndComments()
	if p.pos >= len(p.src) {
		return DelimNone, &ParseError{
			Code:    ErrCodeUnmatchedDelim,
			Pos:     p.pos,
			Message: "expected delimiter token",
		}
	}
	if p.src[p.pos] == '\\' {
		cmd, nextPos := p.peekCommand()
		if cmd == "" {
			return DelimNone, &ParseError{
				Code:    ErrCodeUnmatchedDelim,
				Pos:     p.pos,
				Message: "trailing backslash after delimiter command",
			}
		}
		if d, ok := LookupDelimiter("\\" + cmd); ok {
			p.pos = nextPos
			return d, nil
		}
		return DelimNone, &ParseError{
			Code:    ErrCodeUnmatchedDelim,
			Pos:     p.pos,
			Message: fmt.Sprintf("unsupported delimiter \\%s", cmd),
		}
	}
	ch := p.src[p.pos : p.pos+1]
	if d, ok := LookupDelimiter(ch); ok {
		p.pos++
		return d, nil
	}
	return DelimNone, &ParseError{
		Code:    ErrCodeUnmatchedDelim,
		Pos:     p.pos,
		Message: fmt.Sprintf("unsupported delimiter %q", ch),
	}
}

func (p *texParser) parseLeftRight() (Node, error) {
	if err := p.enter(); err != nil {
		return nil, err
	}
	defer p.leave()
	leftDelim, err := p.parseDelimiter()
	if err != nil {
		return nil, err
	}
	var parts []Node
	var mids []DelimKind
	for {
		part, stopTok, err := p.parseSequence(stopRight)
		if err != nil {
			return nil, err
		}
		parts = append(parts, part)
		if stopTok == "\\middle" {
			_, nextPos := p.peekCommand()
			p.pos = nextPos
			midDelim, err := p.parseDelimiter()
			if err != nil {
				return nil, err
			}
			mids = append(mids, midDelim)
			continue
		}
		if stopTok != "\\right" {
			return nil, &ParseError{
				Code:    ErrCodeUnmatchedDelim,
				Pos:     p.pos,
				Message: "missing \\right delimiter",
			}
		}
		_, nextPos := p.peekCommand()
		p.pos = nextPos
		rightDelim, err := p.parseDelimiter()
		if err != nil {
			return nil, err
		}
		if len(mids) == 0 {
			return &DelimNode{Left: leftDelim, Right: rightDelim, Body: parts[0]}, nil
		}
		return &DelimNode{Left: leftDelim, Right: rightDelim, Parts: parts, Mids: mids}, nil
	}
}

func (p *texParser) parseManualDelim(scale float32) (Node, error) {
	d, err := p.parseDelimiter()
	if err != nil {
		return nil, err
	}
	return &DelimNode{Left: d, Right: DelimNone, FixedH: scale}, nil
}

func (p *texParser) parseOverUnder(cmd string) (Node, error) {
	if err := p.enter(); err != nil {
		return nil, err
	}
	defer p.leave()
	ann, err := p.parseRequiredArg()
	if err != nil {
		return nil, err
	}
	base, err := p.parseRequiredArg()
	if err != nil {
		return nil, err
	}
	if cmd == "underset" {
		return &OverUnderNode{Base: base, Under: ann}, nil
	}
	return &OverUnderNode{Base: base, Over: ann}, nil
}

func (p *texParser) parseTextColor() (Node, error) {
	if err := p.enter(); err != nil {
		return nil, err
	}
	defer p.leave()
	name, err := p.parsePlainArg()
	if err != nil {
		return nil, err
	}
	body, err := p.parseRequiredArg()
	if err != nil {
		return nil, err
	}
	return &ColorNode{Name: name, Body: body}, nil
}

func (p *texParser) parseNot() (Node, error) {
	p.skipSpaceAndComments()
	if p.pos >= len(p.src) {
		return nil, &ParseError{
			Code:    ErrCodeMissingArg,
			Pos:     p.pos,
			Message: "missing symbol after \\not",
		}
	}
	if p.src[p.pos] == '\\' {
		cmd, nextPos := p.peekCommand()
		if glyph, ok := negatedSymbolTable[cmd]; ok {
			p.pos = nextPos
			return &AtomNode{Text: glyph, Class: AtomRel}, nil
		}
		if sym, ok := symbolTable[cmd]; ok {
			p.pos = nextPos
			return &AtomNode{Text: sym.Glyph + "\u0338", Class: sym.Class}, nil
		}
	}
	ch := p.src[p.pos : p.pos+1]
	if glyph, ok := negatedSymbolTable[ch]; ok {
		p.pos++
		return &AtomNode{Text: glyph, Class: AtomRel}, nil
	}
	r, w := utf8.DecodeRuneInString(p.src[p.pos:])
	p.pos += w
	return &AtomNode{Text: string(r) + "\u0338", Class: AtomRel}, nil
}

func (p *texParser) parsePMod() (Node, error) {
	if err := p.enter(); err != nil {
		return nil, err
	}
	defer p.leave()
	arg, err := p.parseRequiredArg()
	if err != nil {
		return nil, err
	}
	return &RowNode{Items: []Node{
		&SpaceNode{Em: 0.5},
		&AtomNode{Text: "(", Class: AtomOpen},
		&AtomNode{Text: "mod", Class: AtomOrd, Style: StyleRoman},
		&SpaceNode{Em: 0.3},
		arg,
		&AtomNode{Text: ")", Class: AtomClose},
	}}, nil
}

func (p *texParser) parseHSpace() (Node, error) {
	if p.pos < len(p.src) && p.src[p.pos] == '*' {
		p.pos++
	}
	raw, err := p.parsePlainArg()
	if err != nil {
		return nil, err
	}
	em := parseDimensionEm(raw)
	return &SpaceNode{Em: em}, nil
}

func parseDimensionEm(raw string) float32 {
	s := strings.TrimSpace(strings.ToLower(raw))
	unitScale := float32(1.0)
	switch {
	case strings.HasSuffix(s, "em"):
		s = strings.TrimSuffix(s, "em")
		unitScale = 1.0
	case strings.HasSuffix(s, "ex"):
		s = strings.TrimSuffix(s, "ex")
		unitScale = 0.5
	case strings.HasSuffix(s, "mu"):
		s = strings.TrimSuffix(s, "mu")
		unitScale = 1.0 / 18.0
	case strings.HasSuffix(s, "pt"):
		s = strings.TrimSuffix(s, "pt")
		unitScale = 1.0 / 10.0
	case strings.HasSuffix(s, "px"):
		s = strings.TrimSuffix(s, "px")
		unitScale = 1.0 / 14.0
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 32)
	if err != nil {
		return 0.5
	}
	em := float32(v) * unitScale
	if em < -2.0 {
		return -2.0
	}
	if em > 8.0 {
		return 8.0
	}
	return em
}

func (p *texParser) parseTag() (Node, error) {
	starred := false
	if p.pos < len(p.src) && p.src[p.pos] == '*' {
		starred = true
		p.pos++
	}
	raw, err := p.parsePlainArg()
	if err != nil {
		return nil, err
	}
	txt := raw
	if !starred {
		txt = "(" + raw + ")"
	}
	return &RowNode{Items: []Node{
		&SpaceNode{Em: 1.5},
		&AtomNode{Text: txt, Class: AtomOrd, Style: StyleRoman},
	}}, nil
}

func (p *texParser) parseStyledArg(st MathStyle) (Node, error) {
	if err := p.enter(); err != nil {
		return nil, err
	}
	defer p.leave()

	opLimits := false
	if st == StyleOperator && p.pos < len(p.src) && p.src[p.pos] == '*' {
		opLimits = true
		p.pos++
	}
	if st == StyleText || st == StyleOperator {
		txt, err := p.parseVerbatimTextArg()
		if err != nil {
			return nil, err
		}
		if st == StyleOperator {
			return &BigOpNode{Info: BigOpInfo{
				Glyph:         txt,
				Named:         true,
				DefaultLimits: opLimits,
			}}, nil
		}
		return &AtomNode{Text: txt, Class: AtomOrd, Style: StyleText}, nil
	}

	body, err := p.parseRequiredArg()
	if err != nil {
		return nil, err
	}
	return &StyleNode{Font: st, Body: body}, nil
}

func (p *texParser) parsePlainArg() (string, error) {
	p.skipSpaceAndComments()
	if p.pos >= len(p.src) {
		return "", &ParseError{
			Code:    ErrCodeMissingArg,
			Pos:     p.pos,
			Message: "expected braced argument",
		}
	}
	if p.src[p.pos] != '{' {
		r, w := utf8.DecodeRuneInString(p.src[p.pos:])
		p.pos += w
		return string(r), nil
	}
	p.pos++
	start := p.pos
	depth := 1
	for p.pos < len(p.src) && depth > 0 {
		ch := p.src[p.pos]
		if ch == '\\' && p.pos+1 < len(p.src) {
			p.pos += 2
			continue
		}
		if ch == '{' {
			depth++
		} else if ch == '}' {
			depth--
			if depth == 0 {
				val := p.src[start:p.pos]
				p.pos++
				return strings.TrimSpace(val), nil
			}
		}
		p.pos++
	}
	return "", &ParseError{
		Code:    ErrCodeUnclosedGroup,
		Pos:     p.pos,
		Message: "unclosed '{' argument",
	}
}

func (p *texParser) parseVerbatimTextArg() (string, error) {
	p.skipSpaceAndComments()
	if p.pos >= len(p.src) {
		return "", &ParseError{
			Code:    ErrCodeMissingArg,
			Pos:     p.pos,
			Message: "expected text argument",
		}
	}
	if p.src[p.pos] != '{' {
		r, w := utf8.DecodeRuneInString(p.src[p.pos:])
		p.pos += w
		return string(r), nil
	}
	p.pos++
	var b strings.Builder
	depth := 1
	for p.pos < len(p.src) && depth > 0 {
		ch := p.src[p.pos]
		if ch == '\\' {
			cmd, nextPos := p.peekCommand()
			if cmd == "" {
				return "", &ParseError{
					Code:    ErrCodeUnexpectedTok,
					Pos:     p.pos,
					Message: "trailing backslash in text argument",
				}
			}
			p.pos = nextPos
			if sym, ok := symbolTable[cmd]; ok {
				b.WriteString(sym.Glyph)
			} else if _, ok := spacingTable[cmd]; ok {
				b.WriteByte(' ')
			} else {
				b.WriteString(cmd)
			}
			continue
		}
		if ch == '{' {
			depth++
			p.pos++
			continue
		}
		if ch == '}' {
			depth--
			p.pos++
			continue
		}
		if ch == '~' {
			b.WriteByte(' ')
			p.pos++
			continue
		}
		r, w := utf8.DecodeRuneInString(p.src[p.pos:])
		if unicode.IsSpace(r) {
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
		p.pos += w
	}
	if depth != 0 {
		return "", &ParseError{
			Code:    ErrCodeUnclosedGroup,
			Pos:     p.pos,
			Message: "unclosed '{' in text argument",
		}
	}
	return b.String(), nil
}

func (p *texParser) parseEnvironment() (Node, error) {
	if err := p.enter(); err != nil {
		return nil, err
	}
	defer p.leave()

	envName, err := p.parsePlainArg()
	if err != nil {
		return nil, err
	}
	spec, ok := envSpecs[envName]
	if !ok {
		return nil, &ParseError{
			Code:    ErrCodeUnknownEnv,
			Pos:     p.pos,
			Message: fmt.Sprintf("unsupported environment %q", envName),
		}
	}

	var colAligns []byte
	var colRules []bool
	if spec.array {
		colSpec, err := p.parsePlainArg()
		if err != nil {
			return nil, err
		}
		colAligns, colRules = parseArrayColSpec(colSpec)
	}

	var rows [][]Node
	var rowRules []bool
	var curRow []Node
	pendingHLine := false

	for {
		cell, stopTok, err := p.parseSequence(stopEnv)
		if err != nil {
			return nil, err
		}
		switch stopTok {
		case "\\hline":
			pendingHLine = true
			continue
		case "&":
			curRow = append(curRow, cell)
		case "\\\\":
			curRow = append(curRow, cell)
			rows = append(rows, curRow)
			rowRules = append(rowRules, pendingHLine)
			pendingHLine = false
			curRow = nil
		case "\\end":
			_, nextPos := p.peekCommand()
			p.pos = nextPos
			endName, err := p.parsePlainArg()
			if err != nil {
				return nil, err
			}
			if endName != envName {
				return nil, &ParseError{
					Code:    ErrCodeUnclosedEnv,
					Pos:     p.pos,
					Message: fmt.Sprintf("mismatched \\end{%s} for \\begin{%s}", endName, envName),
				}
			}
			if len(curRow) > 0 || !isEmptyNode(cell) {
				curRow = append(curRow, cell)
				rows = append(rows, curRow)
				rowRules = append(rowRules, pendingHLine)
			}
			maxCols := 0
			for _, r := range rows {
				if len(r) > maxCols {
					maxCols = len(r)
				}
			}
			if len(colAligns) < maxCols {
				colAligns = fillColumnAligns(colAligns, maxCols, spec)
			}
			return &EnvNode{
				Name:      envName,
				Left:      spec.left,
				Right:     spec.right,
				ColAligns: colAligns,
				ColRules:  colRules,
				Rows:      rows,
				RowRules:  rowRules,
				Compact:   spec.compact,
				Display:   spec.display,
			}, nil
		default:
			return nil, &ParseError{
				Code:    ErrCodeUnclosedEnv,
				Pos:     p.pos,
				Message: fmt.Sprintf("missing \\end{%s}", envName),
			}
		}
	}
}

func parseArrayColSpec(spec string) ([]byte, []bool) {
	var aligns []byte
	var rules []bool
	nextRule := false
	for i := 0; i < len(spec); i++ {
		switch spec[i] {
		case 'l', 'c', 'r':
			aligns = append(aligns, spec[i])
			rules = append(rules, nextRule)
			nextRule = false
		case '|':
			nextRule = true
		}
	}
	rules = append(rules, nextRule)
	return aligns, rules
}

func fillColumnAligns(existing []byte, cols int, spec envSpec) []byte {
	out := make([]byte, cols)
	for i := 0; i < cols; i++ {
		if i < len(existing) {
			out[i] = existing[i]
			continue
		}
		if spec.altRL {
			if i%2 == 0 {
				out[i] = 'r'
			} else {
				out[i] = 'l'
			}
			continue
		}
		if spec.align != 0 {
			out[i] = spec.align
		} else {
			out[i] = 'c'
		}
	}
	return out
}

func isEmptyNode(n Node) bool {
	if n == nil {
		return true
	}
	if row, ok := n.(*RowNode); ok {
		return len(row.Items) == 0
	}
	return false
}
