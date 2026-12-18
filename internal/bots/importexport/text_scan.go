// Package importexport implements safe read-only Bot importing from Orca,
// OpenClaw, Hermes, and OpenBot plus sanitized offline .tar.gz Bot package
// export and verified extraction.
package importexport

import (
	"context"
	"net/url"
	"path"
	"regexp"
	"strings"
	"unicode"

	"github.com/Rycen7822/NeoWarp/internal/store/redact"
)

// LeftOutSecretLine replaces any imported line that looks like it carries a secret.
const LeftOutSecretLine = "[line left out: it looked like it held a secret]"

// TextFlagKind classifies a safety finding in exported or scanned bot text.
type TextFlagKind string

const (
	FlagSecret        TextFlagKind = "secret"
	FlagPipeToShell   TextFlagKind = "pipe-to-shell"
	FlagSudo          TextFlagKind = "sudo"
	FlagSendsFile     TextFlagKind = "sends-file"
	FlagHiddenUnicode TextFlagKind = "hidden-unicode"
)

// TextFlag identifies one line-numbered risk finding in bot text.
type TextFlag struct {
	Where string       `json:"where,omitempty"`
	Line  int          `json:"line"`
	Kind  TextFlagKind `json:"kind"`
}

var (
	reCamelSplit = regexp.MustCompile(`([a-z0-9])([A-Z])`)
	reSecretLine = regexp.MustCompile(
		`(?i)\b(passwords?|passwd|passcodes?|pins?|api ?keys?|secrets?|tokens?|private ?keys?|cookies?|credentials?|authorization)\b` +
			`.*?(:|=|\bis\b)\s*\S|\bbearer\s+\S`,
	)
	reSecretShape = regexp.MustCompile(
		`\b(sk-[\w-]{8,}|sk-ant-[\w-]{8,}|xox[abprse]-[\w-]{8,}|xapp-[\w-]{8,}|gh[opsu]_[\w]{8,}|` +
			`github_pat_\w{8,}|AKIA[0-9A-Z]{12,}|AIza[\w-]{20,}|tvly-[\w-]{8,}|eyJ[\w-]{10,}\.[\w-]{10,}\.[\w-]{5,})`,
	)
	reURLQuery = regexp.MustCompile(
		`(?i)\b([a-z][a-z0-9+.-]*://)(?:[^\s/@?#"'` + "`" + `<>]+@)?([^\s?#"'` + "`" + `<>]*)\?[^\s#"'` + "`" + `<>]*`,
	)
	reURLUserinfo = regexp.MustCompile(
		`(?i)\b([a-z][a-z0-9+.-]*://)([^\s/@?#"'` + "`" + `<>]+)@([^\s"'` + "`" + `<>]+)`,
	)
	reKeyBegin = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]+-----`)
	reKeyEnd   = regexp.MustCompile(`-----END [A-Z0-9 ]+-----`)
	reFetchSub = regexp.MustCompile(
		`(?i)(?:<\(|\$\(|\b(?:iex|invoke-expression)\s*\(+)\s*(?:curl|wget|irm|iwr|invoke-restmethod|invoke-webrequest)\b|` +
			`\b(?:iex|invoke-expression)\s*\(+\s*new-object\b`,
	)
	reDataOpt    = regexp.MustCompile(`^(?:-d|--data(?:-binary|-raw|-urlencode|-ascii)?|--json)$`)
	reFormOpt    = regexp.MustCompile(`^(?:-F|--form)$`)
	reUploadOpt  = regexp.MustCompile(`^(?:-T|--upload-file)$`)
	reCurlInline = regexp.MustCompile(`^-d@|^-F[^=]*=[@<]`)
	reFormValue  = regexp.MustCompile(`^[^=]*=[@<]`)
	reSepPad     = regexp.MustCompile(`\|\|?|&&|;`)

	secretParamWords = map[string]bool{
		"key": true, "apikey": true, "token": true, "secret": true,
		"password": true, "passwd": true, "pwd": true, "sig": true,
		"signature": true, "auth": true, "credential": true, "credentials": true,
	}
	fetchTools = map[string]bool{
		"curl": true, "wget": true, "irm": true, "iwr": true,
		"invoke-restmethod": true, "invoke-webrequest": true,
	}
	shellTools = map[string]bool{
		"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "fish": true,
		"pwsh": true, "powershell": true, "cmd": true, "iex": true, "invoke-expression": true,
		"python": true, "python3": true, "node": true, "perl": true, "ruby": true,
	}
	cmdSeparators = map[string]bool{
		"|": true, "||": true, "&&": true, ";": true,
	}

	defaultRedactor, _ = redact.NewPipeline(redact.Config{})
)

// RedactBotText strips URL query/auth credentials, removes PEM key blocks, and
// replaces every secret-bearing line with LeftOutSecretLine.
func RedactBotText(text string) (string, int) {
	rawLines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	blocks := markKeyBlockLines(rawLines)
	leftOut := 0
	out := make([]string, 0, len(rawLines))
	for i, raw := range rawLines {
		if blocks[i] == "block" {
			continue
		}
		if blocks[i] == "block-start" {
			leftOut++
			out = append(out, LeftOutSecretLine)
			continue
		}
		cleaned := reURLQuery.ReplaceAllString(raw, "$1$2?...")
		cleaned = stripSecretURLUserinfo(cleaned)
		if looksLikeSecretLine(cleaned) {
			leftOut++
			out = append(out, LeftOutSecretLine)
			continue
		}
		out = append(out, cleaned)
	}
	return strings.Join(out, "\n"), leftOut
}

// ScanBotText scans text line by line and reports secret, risky command, and
// hidden Unicode findings (1-based line numbers).
func ScanBotText(text string) []TextFlag {
	trimmed := strings.TrimPrefix(text, "\uFEFF")
	lines := strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n")
	blocks := markKeyBlockLines(lines)
	var flags []TextFlag
	for i, raw := range lines {
		lineNo := i + 1
		if blocks[i] != "" || looksLikeSecretLine(raw) || reSecretLine.MatchString(raw) || hasSecretURL(raw) {
			flags = append(flags, TextFlag{Line: lineNo, Kind: FlagSecret})
		}
		words := scanCommandWords(raw)
		if detectsPipeToShell(words, raw) {
			flags = append(flags, TextFlag{Line: lineNo, Kind: FlagPipeToShell})
		}
		if detectsSudo(words) {
			flags = append(flags, TextFlag{Line: lineNo, Kind: FlagSudo})
		}
		if detectsSendsFile(words) {
			flags = append(flags, TextFlag{Line: lineNo, Kind: FlagSendsFile})
		}
		if hasHiddenUnicodeLine(raw) {
			flags = append(flags, TextFlag{Line: lineNo, Kind: FlagHiddenUnicode})
		}
	}
	return flags
}

// HasUnsafeText reports whether value contains disallowed control, bidi, or zero-width runes.
func HasUnsafeText(value string) bool {
	for _, r := range value {
		if isUnsafeRune(r) {
			return true
		}
	}
	return false
}

// WithoutUnsafeText replaces every disallowed control, bidi, or zero-width rune with a space.
func WithoutUnsafeText(value string) string {
	var b strings.Builder
	b.Grow(len(value))
	for _, r := range value {
		if isUnsafeRune(r) {
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// WithoutHiddenCharacters blanks disallowed invisible/control runes while preserving '\n' and '\t'.
func WithoutHiddenCharacters(value string) string {
	var b strings.Builder
	b.Grow(len(value))
	for _, r := range value {
		if r == '\n' || r == '\t' {
			b.WriteRune(r)
		} else if isUnsafeRune(r) {
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isUnsafeRune(r rune) bool {
	switch {
	case r >= 0x0000 && r <= 0x001f:
		return true
	case r >= 0x007f && r <= 0x009f:
		return true
	case r == 0x061c || r == 0xfeff:
		return true
	case r >= 0x200b && r <= 0x200f:
		return true
	case r >= 0x202a && r <= 0x202e:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	default:
		return false
	}
}

func hasHiddenUnicodeLine(line string) bool {
	for _, r := range line {
		if r == '\t' || r == '\r' {
			continue
		}
		if isUnsafeRune(r) {
			return true
		}
	}
	return false
}

func markKeyBlockLines(lines []string) []string {
	out := make([]string, len(lines))
	inBlock := false
	for i, raw := range lines {
		starts := !inBlock && reKeyBegin.MatchString(raw)
		if !inBlock && !starts {
			continue
		}
		checkEnd := raw
		if starts {
			checkEnd = reKeyBegin.ReplaceAllString(raw, "")
		}
		inBlock = !reKeyEnd.MatchString(checkEnd)
		if starts {
			out[i] = "block-start"
		} else {
			out[i] = "block"
		}
	}
	return out
}

func splitIdentifierWords(line string) string {
	s := reCamelSplit.ReplaceAllString(line, "$1 $2")
	s = strings.ReplaceAll(s, "_", " ")
	return strings.ReplaceAll(s, "-", " ")
}

func looksLikeSecretLine(line string) bool {
	if reSecretLine.MatchString(splitIdentifierWords(line)) || reSecretShape.MatchString(line) {
		return true
	}
	return matchesCoreRedactor(line)
}

func matchesCoreRedactor(line string) bool {
	if defaultRedactor == nil || strings.TrimSpace(line) == "" {
		return false
	}
	res, err := defaultRedactor.RedactString(context.Background(), redact.SourceEvent, line)
	return err == nil && res.Stats.TotalMatches > 0
}

func isSecretURLUserinfo(scheme, userinfo string) bool {
	if userinfo == "" || userinfo == ":" {
		return false
	}
	if strings.Contains(userinfo, ":") {
		return true
	}
	lower := strings.ToLower(scheme)
	return lower == "http://" || lower == "https://"
}

func stripSecretURLUserinfo(line string) string {
	return reURLUserinfo.ReplaceAllStringFunc(line, func(match string) string {
		parts := reURLUserinfo.FindStringSubmatch(match)
		if len(parts) < 4 || !isSecretURLUserinfo(parts[1], parts[2]) {
			return match
		}
		return parts[1] + parts[3]
	})
}

func hasURLUserinfo(line string) bool {
	for _, parts := range reURLUserinfo.FindAllStringSubmatch(line, -1) {
		if len(parts) >= 3 && isSecretURLUserinfo(parts[1], parts[2]) {
			return true
		}
	}
	return false
}

func hasSecretURL(line string) bool {
	return hasURLUserinfo(line) || hasSecretQueryParam(line)
}

func hasSecretQueryParam(line string) bool {
	tokens := strings.FieldsFunc(line, func(r rune) bool {
		return unicode.IsSpace(r) || r == '"' || r == '\'' || r == '`' || r == '<' || r == '>'
	})
	for _, word := range tokens {
		scheme := strings.Index(word, "://")
		if scheme <= 0 {
			continue
		}
		qIdx := strings.IndexByte(word[scheme:], '?')
		if qIdx < 0 {
			continue
		}
		rawQuery := word[scheme+qIdx+1:]
		if hash := strings.IndexByte(rawQuery, '#'); hash >= 0 {
			rawQuery = rawQuery[:hash]
		}
		if queryHasSecretParam(rawQuery) {
			return true
		}
	}
	return false
}

func queryHasSecretParam(rawQuery string) bool {
	trimmed := strings.TrimRight(rawQuery, ";.,)]}")
	for _, part := range strings.FieldsFunc(trimmed, func(r rune) bool {
		return r == '&' || r == ';'
	}) {
		if part == "" {
			continue
		}
		k, v, hasEq := strings.Cut(part, "=")
		if !hasEq {
			continue
		}
		if unescV, err := url.QueryUnescape(v); err == nil {
			v = unescV
		}
		if strings.TrimSpace(v) == "" {
			continue
		}
		rawKey := k
		if unescK, err := url.QueryUnescape(k); err == nil {
			k = unescK
		}
		if isSecretQueryKey(k) || (k != rawKey && isSecretQueryKey(rawKey)) {
			return true
		}
	}
	return false
}

func isSecretQueryKey(name string) bool {
	for _, part := range strings.FieldsFunc(strings.ToLower(splitIdentifierWords(name)), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if secretParamWords[part] {
			return true
		}
	}
	return false
}

func scanCommandWords(line string) []string {
	padded := reSepPad.ReplaceAllString(line, " $0 ")
	var words []string
	for _, tok := range strings.Fields(padded) {
		w := strings.Trim(tok, "\"'`()")
		if w != "" {
			words = append(words, w)
		}
	}
	return words
}

func commandBaseName(word string) string {
	if strings.HasPrefix(word, "-") {
		return ""
	}
	norm := strings.ReplaceAll(word, `\`, "/")
	base := strings.ToLower(path.Base(norm))
	for _, ext := range []string{".exe", ".cmd", ".bat", ".ps1"} {
		base = strings.TrimSuffix(base, ext)
	}
	return base
}

func startsCommand(words []string, idx int) bool {
	return idx == 0 || cmdSeparators[words[idx-1]] || words[idx-1] == "$"
}

func detectsPipeToShell(words []string, line string) bool {
	if reFetchSub.MatchString(line) {
		return true
	}
	fetched := false
	for i, w := range words {
		if fetchTools[commandBaseName(w)] {
			fetched = true
		} else if fetched && w == "|" {
			next := i + 1
			for next < len(words) && commandBaseName(words[next]) == "sudo" {
				next++
			}
			if next < len(words) && shellTools[commandBaseName(words[next])] {
				return true
			}
		}
	}
	return false
}

func detectsSudo(words []string) bool {
	for i, w := range words {
		if commandBaseName(w) == "sudo" && i+1 < len(words) && startsCommand(words, i) {
			return true
		}
	}
	return false
}

func detectsSendsFile(words []string) bool {
	inCurl := false
	for i, w := range words {
		if commandBaseName(w) == "curl" {
			inCurl = true
			continue
		}
		if !inCurl {
			continue
		}
		if cmdSeparators[w] {
			inCurl = false
			continue
		}
		opt, val := w, ""
		if strings.HasPrefix(w, "--") {
			if eq := strings.IndexByte(w, '='); eq >= 0 {
				opt, val = w[:eq], w[eq+1:]
			} else if i+1 < len(words) {
				val = words[i+1]
			}
		} else if i+1 < len(words) {
			val = words[i+1]
		}
		if reUploadOpt.MatchString(opt) ||
			(reDataOpt.MatchString(opt) && strings.HasPrefix(val, "@")) ||
			(reFormOpt.MatchString(opt) && reFormValue.MatchString(val)) ||
			reCurlInline.MatchString(w) {
			return true
		}
	}
	return false
}
