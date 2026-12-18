// Package groups implements NeoWarp's purely local multi-bot chat rooms backed
// by SQLite (bot_groups, bot_group_messages, bot_group_operations, and
// bot_group_pending), hidden group-<slug> folder reservation, Markdown-aware
// @Name mention handoffs, per-group serialized execution, and one-click Stop.
package groups

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	// ErrAmbiguousMention indicates an @Name matched multiple members or clashed with @everyone.
	ErrAmbiguousMention = errors.New("bots/groups: ambiguous @mention")
	// ErrUnknownLeadingMention indicates a leading @word does not match any group member.
	ErrUnknownLeadingMention = errors.New("bots/groups: leading @mention does not match a group member")
	// ErrReplyBotNotMember indicates reply-mode=bot names a bot that is not in the group.
	ErrReplyBotNotMember = errors.New("bots/groups: default reply bot is not a member of this group")
)

// BotRef identifies a local bot member participating in a group room.
type BotRef struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Paused bool   `json:"paused,omitempty"`
}

// ReplyModeKind controls who replies when an owner message has no explicit @mention.
type ReplyModeKind string

const (
	ReplyModeMention ReplyModeKind = "mention"
	ReplyModeBot     ReplyModeKind = "bot"
	ReplyModeAll     ReplyModeKind = "all"
)

// ReplyMode configures a group's unmentioned reply routing.
type ReplyMode struct {
	Kind  ReplyModeKind `json:"kind"`
	BotID string        `json:"bot_id,omitempty"`
}

// MentionMatchKind classifies one parsed @token.
type MentionMatchKind string

const (
	MentionMember    MentionMatchKind = "member"
	MentionEveryone  MentionMatchKind = "everyone"
	MentionAmbiguous MentionMatchKind = "ambiguous"
	MentionNone      MentionMatchKind = "none"
)

// Mention describes one resolved @mention span in message text.
type Mention struct {
	Start   int
	End     int
	Leading bool
	Match   MentionMatchKind
	IDs     []string
}

// ReplyHandoff identifies a local bot woken by another member's reply.
type ReplyHandoff struct {
	BotID  string
	Offset int
}

// BlankMarkdownCode replaces Markdown fenced code blocks (``` / ~~~), indented
// code blocks, inline code spans, blockquotes (> ...), <quoted_room_history>,
// quoted strings, and rooted @path file references with spaces while preserving
// newlines and exact byte offsets so @Name inside code or quotes never triggers.
func BlankMarkdownCode(text string) string {
	if !strings.ContainsRune(text, '@') {
		return text
	}
	buf := []byte(text)
	blankRange := func(start, end int) {
		if start < 0 {
			start = 0
		}
		if end > len(buf) {
			end = len(buf)
		}
		for i := start; i < end; i++ {
			if buf[i] != '\n' {
				buf[i] = ' '
			}
		}
	}

	blankQuotedRoomHistory(buf, blankRange)
	blankBlockMarkdown(buf, blankRange)
	blankInlineMarkdownAndQuotes(buf, blankRange)
	return string(buf)
}

// ExtractMentions scans text (typically already passed through BlankMarkdownCode)
// for @Name and @everyone tokens using case-insensitive longest member matching.
func ExtractMentions(text string, members []BotRef, replyBoundary bool) []Mention {
	everyoneIDs := make([]string, 0, len(members))
	for _, m := range members {
		everyoneIDs = append(everyoneIDs, m.ID)
	}

	var mentions []Mention
	leadingEnd := 0
	leadingActive := true
	lastEnd := 0

	for i := 0; i < len(text); i++ {
		if text[i] != '@' || i < lastEnd {
			continue
		}
		if i > 0 {
			prev, _ := utf8.DecodeLastRuneInString(text[:i])
			if isMentionPrefixBlocked(prev) {
				continue
			}
		}
		leading := leadingActive && isLeadingGap(text[leadingEnd:i])
		rest := text[i:]

		var matched []BotRef
		longestBytes := 0
		for _, bot := range members {
			if bot.Name == "" {
				continue
			}
			endPos, ok := matchNamePrefix(rest[1:], bot.Name, replyBoundary)
			if !ok {
				continue
			}
			if endPos > longestBytes {
				longestBytes = endPos
				matched = []BotRef{bot}
			} else if endPos == longestBytes {
				matched = append(matched, bot)
			}
		}

		_, isEveryone := matchNamePrefix(rest[1:], "everyone", replyBoundary)
		clash := isEveryone && longestBytes == len("everyone")

		var m Mention
		switch {
		case isEveryone && len(matched) == 0:
			m = Mention{
				Start:   i,
				End:     i + 1 + len("everyone"),
				Leading: leading,
				Match:   MentionEveryone,
				IDs:     append([]string(nil), everyoneIDs...),
			}
		case len(matched) > 0:
			ids := make([]string, len(matched))
			for idx, bot := range matched {
				ids[idx] = bot.ID
			}
			kind := MentionMember
			if len(matched) > 1 || clash {
				kind = MentionAmbiguous
			}
			m = Mention{
				Start:   i,
				End:     i + 1 + longestBytes,
				Leading: leading,
				Match:   kind,
				IDs:     ids,
			}
		default:
			endOff := 1
			for endOff < len(rest) {
				r, size := utf8.DecodeRuneInString(rest[endOff:])
				if unicode.IsSpace(r) || r == '@' {
					break
				}
				endOff += size
			}
			m = Mention{
				Start:   i,
				End:     i + endOff,
				Leading: leading,
				Match:   MentionNone,
			}
		}

		mentions = append(mentions, m)
		lastEnd = m.End
		if leading {
			leadingEnd = m.End
		} else {
			leadingActive = false
		}
	}
	return mentions
}

// ResolveOwnerAudience determines which local member bot IDs an owner message
// addresses, applying BlankMarkdownCode first and falling back to reply mode.
func ResolveOwnerAudience(text string, members []BotRef, mode ReplyMode) ([]string, error) {
	masked := BlankMarkdownCode(text)
	mentions := ExtractMentions(masked, members, false)
	for _, m := range mentions {
		if m.Match == MentionAmbiguous {
			return nil, ErrAmbiguousMention
		}
		if m.Leading && m.Match == MentionNone {
			return nil, ErrUnknownLeadingMention
		}
	}
	seen := make(map[string]bool)
	var targets []string
	for _, m := range mentions {
		for _, id := range m.IDs {
			if !seen[id] {
				seen[id] = true
				targets = append(targets, id)
			}
		}
	}
	if len(targets) > 0 {
		return targets, nil
	}
	kind := mode.Kind
	if kind == "" {
		kind = ReplyModeMention
	}
	switch kind {
	case ReplyModeAll:
		out := make([]string, 0, len(members))
		for _, m := range members {
			out = append(out, m.ID)
		}
		return out, nil
	case ReplyModeBot:
		for _, m := range members {
			if m.ID == mode.BotID {
				return []string{mode.BotID}, nil
			}
		}
		return nil, ErrReplyBotNotMember
	default:
		return nil, nil
	}
}

// ExtractReplyHandoffs returns ordered unique local bot targets mentioned in a
// member's reply outside code/quotes/blockquotes, excluding the speaker, paused
// members, @everyone, ambiguous names, and bots already mailed in this turn.
func ExtractReplyHandoffs(
	reply string,
	members []BotRef,
	speakerBotID string,
	alreadyMailed map[string]bool,
) []ReplyHandoff {
	masked := BlankMarkdownCode(reply)
	memberByID := make(map[string]BotRef, len(members))
	for _, m := range members {
		memberByID[m.ID] = m
	}
	seen := make(map[string]bool)
	var out []ReplyHandoff
	for _, m := range ExtractMentions(masked, members, true) {
		if m.Match != MentionMember || len(m.IDs) != 1 {
			continue
		}
		id := m.IDs[0]
		if id == speakerBotID || seen[id] || alreadyMailed[id] {
			continue
		}
		bot, ok := memberByID[id]
		if !ok || bot.Paused {
			continue
		}
		seen[id] = true
		out = append(out, ReplyHandoff{BotID: id, Offset: m.Start})
	}
	return out
}

func blankQuotedRoomHistory(buf []byte, blankRange func(int, int)) {
	const openTag = "<quoted_room_history>"
	const closeTag = "</quoted_room_history>"
	pos := 0
	for pos < len(buf) {
		idx := strings.Index(string(buf[pos:]), openTag)
		if idx < 0 {
			break
		}
		start := pos + idx
		afterOpen := start + len(openTag)
		endIdx := strings.Index(string(buf[afterOpen:]), closeTag)
		if endIdx < 0 {
			blankRange(start, len(buf))
			break
		}
		end := afterOpen + endIdx + len(closeTag)
		blankRange(start, end)
		pos = end
	}
}

func blankBlockMarkdown(buf []byte, blankRange func(int, int)) {
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0
	prevBlank := true
	inIndentedCode := false

	lineStart := 0
	for lineStart <= len(buf) {
		lineEnd := lineStart
		for lineEnd < len(buf) && buf[lineEnd] != '\n' {
			lineEnd++
		}
		line := buf[lineStart:lineEnd]
		trimmedCR := line
		if len(trimmedCR) > 0 && trimmedCR[len(trimmedCR)-1] == '\r' {
			trimmedCR = trimmedCR[:len(trimmedCR)-1]
		}

		if inFence {
			if ch, count := parseClosingFence(trimmedCR); ch == fenceChar && count >= fenceLen {
				inFence = false
			}
			blankRange(lineStart, lineEnd)
			prevBlank = false
		} else if ch, count := parseOpeningFence(trimmedCR); count >= 3 {
			inFence = true
			inIndentedCode = false
			fenceChar = ch
			fenceLen = count
			blankRange(lineStart, lineEnd)
			prevBlank = false
		} else if isBlockquoteLine(trimmedCR) {
			inIndentedCode = false
			blankRange(lineStart, lineEnd)
			prevBlank = false
		} else if isBlankBytes(trimmedCR) {
			prevBlank = true
		} else if (prevBlank || inIndentedCode) && isIndentedCodeLine(trimmedCR) {
			inIndentedCode = true
			blankRange(lineStart, lineEnd)
			prevBlank = false
		} else {
			inIndentedCode = false
			prevBlank = false
		}

		if lineEnd == len(buf) {
			break
		}
		lineStart = lineEnd + 1
	}
}

func blankInlineMarkdownAndQuotes(buf []byte, blankRange func(int, int)) {
	n := len(buf)
	for i := 0; i < n; {
		ch := buf[i]
		if ch == '`' {
			ticks := 1
			for i+ticks < n && buf[i+ticks] == '`' {
				ticks++
			}
			closeAt := findMatchingBackticks(buf, i+ticks, ticks)
			if closeAt >= 0 {
				blankRange(i, closeAt+ticks)
				i = closeAt + ticks
				continue
			}
			i += ticks
			continue
		}
		if ch == '@' && isQuotedFileRef(buf, i) {
			end := findQuotedFileRefEnd(buf, i)
			blankRange(i, end)
			i = end
			continue
		}
		if ch == '@' && isRootedFileRef(buf, i) {
			end := i + 1
			for end < n && !isASCIIOrUnicodeSpace(buf, end) {
				end++
			}
			blankRange(i, end)
			i = end
			continue
		}
		if ch == '"' {
			closeAt := findSameLineByte(buf, i+1, '"')
			if closeAt >= 0 {
				blankRange(i, closeAt+1)
				i = closeAt + 1
				continue
			}
		}
		if r, size := utf8.DecodeRune(buf[i:]); r == '\u201c' {
			closeAt := findClosingCurlyQuote(buf, i+size)
			if closeAt >= 0 {
				_, closeSize := utf8.DecodeRune(buf[closeAt:])
				blankRange(i, closeAt+closeSize)
				i = closeAt + closeSize
				continue
			}
		}
		i++
	}
}

func parseOpeningFence(line []byte) (byte, int) {
	i := skipUpToThreeSpaces(line)
	if i >= len(line) || (line[i] != '`' && line[i] != '~') {
		return 0, 0
	}
	ch := line[i]
	count := 0
	for i+count < len(line) && line[i+count] == ch {
		count++
	}
	if count < 3 {
		return 0, 0
	}
	if ch == '`' {
		for j := i + count; j < len(line); j++ {
			if line[j] == '`' {
				return 0, 0
			}
		}
	}
	return ch, count
}

func parseClosingFence(line []byte) (byte, int) {
	i := skipUpToThreeSpaces(line)
	if i >= len(line) || (line[i] != '`' && line[i] != '~') {
		return 0, 0
	}
	ch := line[i]
	count := 0
	for i+count < len(line) && line[i+count] == ch {
		count++
	}
	for j := i + count; j < len(line); j++ {
		if line[j] != ' ' && line[j] != '\t' {
			return 0, 0
		}
	}
	return ch, count
}

func skipUpToThreeSpaces(line []byte) int {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	return i
}

func isBlockquoteLine(line []byte) bool {
	i := skipUpToThreeSpaces(line)
	return i < len(line) && line[i] == '>'
}

func isBlankBytes(line []byte) bool {
	for _, b := range line {
		if b != ' ' && b != '\t' {
			return false
		}
	}
	return true
}

func isIndentedCodeLine(line []byte) bool {
	if len(line) > 0 && line[0] == '\t' {
		return true
	}
	return len(line) >= 4 && line[0] == ' ' && line[1] == ' ' && line[2] == ' ' && line[3] == ' '
}

func findMatchingBackticks(buf []byte, start, ticks int) int {
	n := len(buf)
	for i := start; i < n; {
		if buf[i] == '\n' && ((i+1 < n && buf[i+1] == '\n') || (i+2 < n && buf[i+1] == '\r' && buf[i+2] == '\n')) {
			return -1
		}
		if buf[i] == '`' {
			run := 1
			for i+run < n && buf[i+run] == '`' {
				run++
			}
			if run == ticks {
				return i
			}
			i += run
			continue
		}
		i++
	}
	return -1
}

func isQuotedFileRef(buf []byte, at int) bool {
	return at+1 < len(buf) && buf[at+1] == '"'
}

func findQuotedFileRefEnd(buf []byte, at int) int {
	closeAt := findSameLineByte(buf, at+2, '"')
	if closeAt < 0 {
		return at + 1
	}
	return closeAt + 1
}

func isRootedFileRef(buf []byte, at int) bool {
	if at+1 >= len(buf) {
		return false
	}
	c := buf[at+1]
	if c == '/' || c == '\\' || c == '~' {
		return true
	}
	if at+3 < len(buf) && ((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')) &&
		buf[at+2] == ':' && (buf[at+3] == '/' || buf[at+3] == '\\') {
		return true
	}
	return false
}

func findSameLineByte(buf []byte, start int, target byte) int {
	for i := start; i < len(buf); i++ {
		if buf[i] == '\n' {
			return -1
		}
		if target == '"' && buf[i] == '\\' && i+1 < len(buf) && (buf[i+1] == '"' || buf[i+1] == '\\') {
			i++
			continue
		}
		if buf[i] == target {
			return i
		}
	}
	return -1
}

func findClosingCurlyQuote(buf []byte, start int) int {
	for i := start; i < len(buf); {
		if buf[i] == '\n' {
			return -1
		}
		r, size := utf8.DecodeRune(buf[i:])
		if r == '\u201d' {
			return i
		}
		i += size
	}
	return -1
}

func isASCIIOrUnicodeSpace(buf []byte, at int) bool {
	r, _ := utf8.DecodeRune(buf[at:])
	return unicode.IsSpace(r)
}

func isMentionPrefixBlocked(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '.' || r == '@'
}

func isLeadingGap(s string) bool {
	for _, r := range s {
		if unicode.IsSpace(r) || r == ',' || r == ':' || r == '!' || r == '?' {
			continue
		}
		return false
	}
	return true
}

func matchNamePrefix(afterAt, name string, replyBoundary bool) (int, bool) {
	if name == "" {
		return 0, false
	}
	i, j := 0, 0
	for j < len(name) {
		if i >= len(afterAt) {
			return 0, false
		}
		r1, s1 := utf8.DecodeRuneInString(afterAt[i:])
		r2, s2 := utf8.DecodeRuneInString(name[j:])
		if unicode.ToLower(r1) != unicode.ToLower(r2) {
			return 0, false
		}
		i += s1
		j += s2
	}
	if !isValidMentionEnd(afterAt[i:], replyBoundary) {
		return 0, false
	}
	return i, true
}

func isValidMentionEnd(tail string, replyBoundary bool) bool {
	if tail == "" {
		return true
	}
	r, size := utf8.DecodeRuneInString(tail)
	if replyBoundary {
		return !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_')
	}
	if unicode.IsSpace(r) || r == ',' || r == ':' || r == ';' || r == '!' || r == '?' || r == ')' {
		return true
	}
	if r == '.' {
		if len(tail) == size {
			return true
		}
		next, _ := utf8.DecodeRuneInString(tail[size:])
		return unicode.IsSpace(next)
	}
	return false
}
