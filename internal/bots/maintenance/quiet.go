package maintenance

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// QuietMarker is the standalone token a bot emits to stay silent.
const QuietMarker = "NO_REPLY"

// QuietAnswerContext describes the turn state when evaluating a bot reply for NO_REPLY.
type QuietAnswerContext struct {
	BotAnswer        bool
	Streaming        bool
	InAutomationTurn bool
	InActingTurn     bool
}

// QuietAnswerResult reports how a bot reply should be presented to the owner.
type QuietAnswerResult struct {
	Quiet           bool
	Text            string
	NothingToReport bool
}

// IsQuietBotResult reports whether message consists solely of NO_REPLY marker
// line(s) (allowing Markdown wrapping and short glued tokens, while rejecting
// identifiers like NO_REPLY_TOKEN or prose). Runs in linear time (ReDoS-safe).
func IsQuietBotResult(message string) bool {
	if !strings.Contains(message, QuietMarker) {
		return false
	}
	sawLine := false
	for _, rawLine := range strings.Split(message, "\n") {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" {
			continue
		}
		sawLine = true
		if !isMarkerToken(trimmed) {
			return false
		}
	}
	return sawLine
}

// IsGrowingQuietMarker reports whether a streaming prefix could still grow into
// a NO_REPLY marker, allowing renderers to hold it back without visual flicker.
func IsGrowingQuietMarker(text string) bool {
	bare := stripLeadingDressing(strings.TrimLeft(text, " \t\r\n"))
	if bare == "" {
		return false
	}
	return strings.HasPrefix(QuietMarker, bare) || isMarkerToken(bare)
}

// StripQuietBotMarker removes leading or trailing NO_REPLY markers from a mixed
// reply when non-empty prose remains; otherwise it returns message unchanged.
func StripQuietBotMarker(message string) string {
	if !strings.Contains(message, QuietMarker) {
		return message
	}
	cleaned := withoutTrailingMarker(withoutLeadingMarker(message), isMarkerToken)
	if strings.TrimSpace(cleaned) != "" && !IsQuietBotResult(cleaned) {
		return cleaned
	}
	return message
}

// QuietBotResultText returns empty string for a quiet reply, or the cleaned
// prose with any leading/trailing NO_REPLY marker stripped.
func QuietBotResultText(message string) string {
	if IsQuietBotResult(message) {
		return ""
	}
	return StripQuietBotMarker(message)
}

// QuietSaysNothingToReport reports whether a settled quiet turn should render
// "Nothing to report" rather than silent suppression (automation or acting turns).
func QuietSaysNothingToReport(ctx QuietAnswerContext) bool {
	return !ctx.InAutomationTurn && !ctx.InActingTurn
}

// EvaluateQuietAnswer classifies a bot reply for rendering, holding back growing
// NO_REPLY prefixes while streaming and separating quiet no-ops ("Nothing to
// report") from silent suppression on turns that already acted.
func EvaluateQuietAnswer(words string, ctx QuietAnswerContext) QuietAnswerResult {
	if !ctx.BotAnswer {
		return QuietAnswerResult{Quiet: false, Text: words, NothingToReport: false}
	}
	if ctx.Streaming {
		held := withoutTrailingMarker(withoutLeadingMarker(words), IsGrowingQuietMarker)
		return QuietAnswerResult{Quiet: false, Text: held, NothingToReport: false}
	}
	if !IsQuietBotResult(words) {
		return QuietAnswerResult{Quiet: false, Text: StripQuietBotMarker(words), NothingToReport: false}
	}
	return QuietAnswerResult{
		Quiet:           true,
		Text:            "",
		NothingToReport: QuietSaysNothingToReport(ctx),
	}
}

func isMarkerToken(token string) bool {
	if token == "" || hasAnyWhitespace(token) {
		return false
	}
	rest := stripLeadingDressing(token)
	if !strings.HasPrefix(rest, QuietMarker) {
		return false
	}
	tail := rest[len(QuietMarker):]
	if tail == "" {
		return true
	}
	if isPunctOrDressingOnly(tail) {
		return true
	}
	r, _ := utf8.DecodeRuneInString(tail)
	if r == '_' || unicode.IsSpace(r) {
		return false
	}
	return utf8.RuneCountInString(tail) <= 16
}

func stripLeadingDressing(s string) string {
	return strings.TrimLeft(s, "`*_")
}

func isPunctOrDressingOnly(s string) bool {
	for _, r := range s {
		switch r {
		case '`', '*', '_', '.', '!':
		default:
			return false
		}
	}
	return true
}

func hasAnyWhitespace(s string) bool {
	for _, r := range s {
		if unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

func withoutLeadingMarker(message string) string {
	trimmed := strings.TrimLeftFunc(message, unicode.IsSpace)
	if trimmed == "" {
		return message
	}
	cur := trimmed
	strippedLine := false
	for {
		nl := strings.IndexByte(cur, '\n')
		if nl < 0 {
			break
		}
		line := strings.TrimSpace(cur[:nl])
		if line == "" && strippedLine {
			cur = cur[nl+1:]
			continue
		}
		if isMarkerToken(line) {
			strippedLine = true
			cur = cur[nl+1:]
			continue
		}
		break
	}
	if strippedLine {
		return cur
	}
	if strings.HasPrefix(trimmed, QuietMarker) {
		spaceAt := strings.IndexAny(trimmed, " \t")
		if spaceAt > 0 && isMarkerToken(trimmed[:spaceAt]) {
			rest := strings.TrimLeft(trimmed[spaceAt:], " \t")
			if rest != "" {
				return rest
			}
		}
	}
	return message
}

func withoutTrailingMarker(message string, matchFn func(string) bool) string {
	trimmedEnd := strings.TrimRightFunc(message, unicode.IsSpace)
	end := len(trimmedEnd)
	lastLineMatches := matchFn
	if end < len(message) && strings.ContainsRune(message[end:], '\n') {
		lastLineMatches = isMarkerToken
	}
	skipped := false
	for end > 0 {
		start := strings.LastIndexByte(message[:end], '\n') + 1
		line := strings.TrimRight(message[start:end], " \t\r")
		words := strings.TrimLeft(line, " \t")
		matcher := lastLineMatches
		if skipped {
			matcher = isMarkerToken
		}
		if matcher(words) || (skipped && words == "") {
			skipped = true
			end = start - 1
			continue
		}
		if idx, tok, ok := trailingInlineToken(line); ok && matcher(tok) {
			return message[:start+idx+1]
		}
		if skipped {
			return message[:start+len(line)]
		}
		return message
	}
	if skipped {
		return ""
	}
	return message
}

func trailingInlineToken(line string) (int, string, bool) {
	trimmed := strings.TrimRight(line, " \t")
	if trimmed == "" {
		return 0, "", false
	}
	lastSpace := strings.LastIndexAny(trimmed, " \t")
	if lastSpace <= 0 {
		return 0, "", false
	}
	token := trimmed[lastSpace+1:]
	bare := stripLeadingDressing(token)
	if !strings.HasPrefix(bare, "N") {
		return 0, "", false
	}
	before := strings.TrimRight(trimmed[:lastSpace], " \t")
	if before == "" {
		return 0, "", false
	}
	punct := before[len(before)-1]
	if punct != '.' && punct != '!' && punct != '?' {
		return 0, "", false
	}
	return len(before) - 1, token, true
}
