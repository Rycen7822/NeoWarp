package workspace

import (
	"strings"

	"github.com/egoist/mygo/ui/editor"

	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
)

const (
	warpLexGround uint64 = 0
	warpLexDQuote uint64 = 1
	warpLexSQuote uint64 = 2
	warpLexBQuote uint64 = 3
)

var warpCmdLang = &editor.Language{
	Name:        "WarpCommand",
	LineComment: "#",
	Brackets: []editor.BracketPair{
		{Open: "(", Close: ")"},
		{Open: "[", Close: "]"},
		{Open: "{", Close: "}"},
	},
	WordChars: "-./$",
	TabSize:   2,
	Tokenizer: editor.TokenizerFunc(tokenizeWarpCommandLine),
}

func warpCommandLanguage() *editor.Language {
	return warpCmdLang
}

func applyWarpCommandSyntaxTheme(edTh *editor.Theme, pal theme.DerivedPalette) {
	if edTh == nil {
		return
	}
	bg := pal.Raw.Background.Solid()
	ansi := pal.Raw.ANSI.Normal
	pick := func(c theme.RGBA) theme.RGBA {
		return theme.ForegroundColorWithMinimumContrast(c.Solid(), bg, theme.MinContrastText)
	}
	green := ToStyleColor(pick(ansi.Green))
	blue := ToStyleColor(pick(ansi.Blue))
	yellow := ToStyleColor(pick(ansi.Yellow))
	magenta := ToStyleColor(pick(ansi.Magenta))
	cyan := ToStyleColor(pick(ansi.Cyan))
	comment := ToStyleColor(pal.TextHint)

	edTh.Tokens[editor.TokenFunction] = editor.TokenStyle{Color: green}
	edTh.Tokens[editor.TokenProperty] = editor.TokenStyle{Color: blue}
	edTh.Tokens[editor.TokenType] = editor.TokenStyle{Color: yellow}
	edTh.Tokens[editor.TokenVariable] = editor.TokenStyle{Color: magenta}
	edTh.Tokens[editor.TokenString] = editor.TokenStyle{Color: cyan}
	edTh.Tokens[editor.TokenLink] = editor.TokenStyle{Color: cyan}
	edTh.Tokens[editor.TokenKeyword] = editor.TokenStyle{Color: magenta}
	edTh.Tokens[editor.TokenOperator] = editor.TokenStyle{Color: blue}
	edTh.Tokens[editor.TokenNumber] = editor.TokenStyle{Color: yellow}
	edTh.Tokens[editor.TokenComment] = editor.TokenStyle{Color: comment}
}

func emitWarpToken(dst []editor.Token, end int, kind editor.TokenKind) []editor.Token {
	if end <= 0 {
		return dst
	}
	if n := len(dst); n > 0 {
		if end <= dst[n-1].End {
			return dst
		}
		if dst[n-1].Kind == kind {
			dst[n-1].End = end
			return dst
		}
	}
	return append(dst, editor.Token{End: end, Kind: kind})
}

func tokenizeWarpCommandLine(line string, state uint64, dst []editor.Token) ([]editor.Token, uint64) {
	n := len(line)
	if n == 0 {
		return dst, state
	}
	if cap(dst) == 0 {
		est := n / 6
		if est < 8 {
			est = 8
		} else if est > 256 {
			est = 256
		}
		dst = make([]editor.Token, 0, est)
	}
	i := 0
	if state != warpLexGround {
		var closed bool
		i, dst, closed = scanWarpQuoted(line, 0, state, dst)
		if !closed {
			return dst, state
		}
		state = warpLexGround
	}

	expectCmd := true
	curCmd := ""
	prevSub := ""
	argPos := 0

	for i < n {
		if line[i] == ' ' || line[i] == '\t' {
			for i < n && (line[i] == ' ' || line[i] == '\t') {
				i++
			}
			dst = emitWarpToken(dst, i, editor.TokenText)
			continue
		}

		ch := line[i]
		if ch == '#' {
			dst = emitWarpToken(dst, n, editor.TokenComment)
			return dst, warpLexGround
		}

		if opEnd, resetsCmd := matchWarpOperator(line, i); opEnd > i {
			i = opEnd
			dst = emitWarpToken(dst, i, editor.TokenOperator)
			if resetsCmd {
				expectCmd = true
				curCmd = ""
				prevSub = ""
				argPos = 0
			}
			continue
		}

		if ch == '"' || ch == '\'' || ch == '`' {
			qState := quoteStateForByte(ch)
			var closed bool
			i, dst, closed = scanWarpQuoted(line, i+1, qState, dst)
			if !closed {
				return dst, qState
			}
			if expectCmd {
				expectCmd = false
			} else {
				argPos++
			}
			continue
		}

		if ch == '$' {
			end := scanWarpVariable(line, i)
			dst = emitWarpToken(dst, end, editor.TokenVariable)
			i = end
			if expectCmd {
				expectCmd = false
			} else {
				argPos++
			}
			continue
		}

		start := i
		for i < n && !isWarpWordBreak(line[i]) {
			if line[i] == '\\' && i+1 < n {
				i += 2
				continue
			}
			i++
		}
		if i == start {
			i++
			dst = emitWarpToken(dst, i, editor.TokenText)
			continue
		}

		word := line[start:i]
		if expectCmd {
			if eq := splitEnvAssignment(word); eq > 0 {
				dst = emitWarpToken(dst, start+eq, editor.TokenVariable)
				dst = emitWarpToken(dst, start+eq+1, editor.TokenOperator)
				valStart := start + eq + 1
				if valStart < i {
					dst = emitWarpWordWithVars(line, valStart, i, editor.TokenString, dst)
				}
				for i < n {
					c := line[i]
					if c == '"' || c == '\'' || c == '`' {
						qState := quoteStateForByte(c)
						var closed bool
						i, dst, closed = scanWarpQuoted(line, i+1, qState, dst)
						if !closed {
							return dst, qState
						}
						continue
					}
					if c == '$' {
						end := scanWarpVariable(line, i)
						dst = emitWarpToken(dst, end, editor.TokenVariable)
						i = end
						continue
					}
					if isWarpWordBreak(c) {
						break
					}
					segStart := i
					for i < n && !isWarpWordBreak(line[i]) {
						if line[i] == '\\' && i+1 < n {
							i += 2
							continue
						}
						i++
					}
					dst = emitWarpWordWithVars(line, segStart, i, editor.TokenString, dst)
				}
				continue
			}
			low := strings.ToLower(word)
			if warpShellKeywords[low] {
				dst = emitWarpToken(dst, i, editor.TokenKeyword)
				if !warpCommandPrefixKeywords[low] {
					expectCmd = false
					curCmd = low
					argPos = 0
				}
				continue
			}
			dst = emitWarpWordWithVars(line, start, i, editor.TokenFunction, dst)
			expectCmd = false
			curCmd = normalizeCommandName(word)
			prevSub = ""
			argPos = 0
			continue
		}

		if strings.HasPrefix(word, "-") && len(word) > 1 {
			if eq := strings.IndexByte(word, '='); eq > 1 {
				dst = emitWarpToken(dst, start+eq, editor.TokenType)
				dst = emitWarpToken(dst, start+eq+1, editor.TokenOperator)
				if start+eq+1 < i {
					dst = emitWarpWordWithVars(line, start+eq+1, i, editor.TokenString, dst)
				}
			} else {
				dst = emitWarpToken(dst, i, editor.TokenType)
			}
			argPos++
			continue
		}

		if argPos == 0 && isKnownWarpSubcommand(curCmd, word) {
			dst = emitWarpToken(dst, i, editor.TokenProperty)
			prevSub = strings.ToLower(word)
			argPos++
			continue
		}
		if argPos == 1 && isKnownNestedWarpSubcommand(curCmd, prevSub, word) {
			dst = emitWarpToken(dst, i, editor.TokenProperty)
			argPos++
			continue
		}

		if isWarpPureNumber(word) {
			dst = emitWarpToken(dst, i, editor.TokenNumber)
		} else if isWarpPathOrURL(word) {
			dst = emitWarpWordWithVars(line, start, i, editor.TokenLink, dst)
		} else {
			dst = emitWarpWordWithVars(line, start, i, editor.TokenText, dst)
		}
		argPos++
	}
	return dst, warpLexGround
}

func quoteStateForByte(ch byte) uint64 {
	switch ch {
	case '"':
		return warpLexDQuote
	case '\'':
		return warpLexSQuote
	default:
		return warpLexBQuote
	}
}

func scanWarpQuoted(line string, start int, qState uint64, dst []editor.Token) (int, []editor.Token, bool) {
	var closeCh byte
	allowVar := false
	allowEsc := false
	switch qState {
	case warpLexDQuote:
		closeCh = '"'
		allowVar = true
		allowEsc = true
	case warpLexSQuote:
		closeCh = '\''
	default:
		closeCh = '`'
		allowEsc = true
	}

	n := len(line)
	i := start
	for i < n {
		ch := line[i]
		if allowEsc && ch == '\\' && i+1 < n {
			i += 2
			continue
		}
		if allowVar && ch == '$' {
			if i > 0 {
				dst = emitWarpToken(dst, i, editor.TokenString)
			}
			end := scanWarpVariable(line, i)
			dst = emitWarpToken(dst, end, editor.TokenVariable)
			i = end
			continue
		}
		if ch == closeCh {
			i++
			dst = emitWarpToken(dst, i, editor.TokenString)
			return i, dst, true
		}
		i++
	}
	dst = emitWarpToken(dst, n, editor.TokenString)
	return n, dst, false
}

func scanWarpVariable(line string, start int) int {
	n := len(line)
	i := start + 1
	if i >= n {
		return i
	}
	if line[i] == '{' {
		i++
		for i < n && line[i] != '}' {
			i++
		}
		if i < n {
			i++
		}
		return i
	}
	if line[i] == '(' {
		return i + 1
	}
	if warpSpecialVarTable[line[i]] {
		return i + 1
	}
	for i < n && (warpAlphaNumTable[line[i]] || line[i] == '_' || line[i] == ':') {
		i++
	}
	return i
}

func emitWarpWordWithVars(line string, start, end int, baseKind editor.TokenKind, dst []editor.Token) []editor.Token {
	i := start
	for i < end {
		dollar := strings.IndexByte(line[i:end], '$')
		if dollar < 0 {
			return emitWarpToken(dst, end, baseKind)
		}
		pos := i + dollar
		if pos > i {
			dst = emitWarpToken(dst, pos, baseKind)
		}
		vEnd := min(scanWarpVariable(line, pos), end)
		dst = emitWarpToken(dst, vEnd, editor.TokenVariable)
		i = vEnd
	}
	return dst
}

func matchWarpOperator(line string, i int) (end int, resetsCmd bool) {
	n := len(line)
	switch line[i] {
	case '&':
		if i+1 < n {
			next := line[i+1]
			if next == '&' {
				return i + 2, true
			}
			if next == '>' {
				return i + 2, false
			}
		}
		return i + 1, true
	case '|':
		if i+1 < n && line[i+1] == '|' {
			return i + 2, true
		}
		return i + 1, true
	case ';':
		return i + 1, true
	case '>':
		if i+1 < n && line[i+1] == '>' {
			return i + 2, false
		}
		return i + 1, false
	case '<':
		if i+1 < n && line[i+1] == '<' {
			return i + 2, false
		}
		return i + 1, false
	case '(':
		return i + 1, true
	case ')':
		return i + 1, false
	case '2':
		if i+1 < n && line[i+1] == '>' {
			if i+3 < n && line[i+2] == '&' && line[i+3] == '1' {
				return i + 4, false
			}
			return i + 2, false
		}
	case '1':
		if i+3 < n && line[i+1] == '>' && line[i+2] == '&' && line[i+3] == '2' {
			return i + 4, false
		}
	}
	return i, false
}

var warpWordBreakTable = [256]bool{
	' ': true, '\t': true, '|': true, '&': true, ';': true,
	'<': true, '>': true, '(': true, ')': true,
	'"': true, '\'': true, '`': true,
}

var warpSpecialVarTable = [256]bool{
	'?': true, '#': true, '@': true, '*': true, '!': true, '$': true, '-': true,
	'0': true, '1': true, '2': true, '3': true, '4': true,
	'5': true, '6': true, '7': true, '8': true, '9': true,
}

var warpAlphaNumTable = func() [256]bool {
	var t [256]bool
	for c := byte('a'); c <= 'z'; c++ {
		t[c] = true
	}
	for c := byte('A'); c <= 'Z'; c++ {
		t[c] = true
	}
	for c := byte('0'); c <= '9'; c++ {
		t[c] = true
	}
	return t
}()

func isWarpWordBreak(b byte) bool {
	return warpWordBreakTable[b]
}

func isWarpPathOrURL(word string) bool {
	if len(word) >= 2 && word[1] == ':' {
		return true
	}
	for i := 0; i < len(word); i++ {
		if word[i] == '/' || word[i] == '\\' {
			return true
		}
	}
	return false
}

func splitEnvAssignment(word string) int {
	eq := strings.IndexByte(word, '=')
	if eq <= 0 {
		return -1
	}
	for i := 0; i < eq; i++ {
		c := word[i]
		if i == 0 && !(c == '_' || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')) {
			return -1
		}
		if !(c == '_' || isAlphaNum(c)) {
			return -1
		}
	}
	return eq
}

func isAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func isWarpPureNumber(word string) bool {
	if word == "" {
		return false
	}
	dots := 0
	for i := 0; i < len(word); i++ {
		c := word[i]
		if c == '.' {
			dots++
			if dots > 1 {
				return false
			}
			continue
		}
		if c < '0' || c > '9' {
			return false
		}
	}
	return word != "."
}

var warpShellKeywords = map[string]bool{
	"if": true, "then": true, "else": true, "elif": true, "fi": true,
	"for": true, "in": true, "do": true, "done": true, "while": true,
	"until": true, "case": true, "esac": true, "function": true,
	"return": true, "break": true, "continue": true, "local": true,
	"export": true, "unset": true, "declare": true, "typeset": true,
	"readonly": true, "source": true, "alias": true, "unalias": true,
	"sudo": true, "env": true, "time": true, "nohup": true,
	"command": true, "builtin": true, "exec": true, "eval": true,
	"foreach": true, "try": true, "catch": true, "finally": true,
	"switch": true, "param": true, "begin": true, "process": true, "end": true,
}

var warpCommandPrefixKeywords = map[string]bool{
	"sudo": true, "env": true, "time": true, "nohup": true,
	"command": true, "builtin": true, "exec": true, "then": true,
	"do": true, "else": true, "if": true, "while": true, "until": true,
}

var warpGHSubcommands = map[string]bool{
	"pr": true, "issue": true, "repo": true, "run": true,
	"workflow": true, "release": true, "auth": true, "gist": true,
}

var (
	warpSubcmdIndex       map[string]map[string]struct{}
	warpNestedSubcmdIndex map[string]map[string]map[string]struct{}
)

func init() {
	warpSubcmdIndex = make(map[string]map[string]struct{}, len(commandSubcommandSpecs)+1)
	for cmd, specs := range commandSubcommandSpecs {
		set := make(map[string]struct{}, len(specs))
		for _, sp := range specs {
			set[sp.name] = struct{}{}
		}
		warpSubcmdIndex[cmd] = set
	}
	ghSet := make(map[string]struct{}, len(warpGHSubcommands))
	for sub := range warpGHSubcommands {
		ghSet[sub] = struct{}{}
	}
	warpSubcmdIndex["gh"] = ghSet

	warpNestedSubcmdIndex = make(map[string]map[string]map[string]struct{}, len(nestedSubcommandSpecs))
	for key, specs := range nestedSubcommandSpecs {
		cmd, sub, ok := strings.Cut(key, ":")
		if !ok {
			continue
		}
		bySub := warpNestedSubcmdIndex[cmd]
		if bySub == nil {
			bySub = make(map[string]map[string]struct{}, 2)
			warpNestedSubcmdIndex[cmd] = bySub
		}
		set := make(map[string]struct{}, len(specs))
		for _, sp := range specs {
			set[sp.name] = struct{}{}
		}
		bySub[sub] = set
	}
}

func isKnownWarpSubcommand(cmd, word string) bool {
	set, ok := warpSubcmdIndex[cmd]
	if !ok {
		return false
	}
	_, found := set[strings.ToLower(word)]
	return found
}

func isKnownNestedWarpSubcommand(cmd, sub, word string) bool {
	bySub, ok := warpNestedSubcmdIndex[cmd]
	if !ok {
		return false
	}
	set, ok := bySub[sub]
	if !ok {
		return false
	}
	_, found := set[strings.ToLower(word)]
	return found
}
