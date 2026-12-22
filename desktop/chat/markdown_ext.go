package chat

import (
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
)

const (
	DefaultOversizeParagraphBytes = 32 << 10
	openuiStreamCoalesceWindow    = 40 * time.Millisecond
)

func activeFindQuery(state *SessionState) string {
	if state == nil || state.Find == nil || !state.Find.Open.Get() {
		return ""
	}
	return strings.TrimSpace(state.Find.Query.Get())
}

func isActiveFindRow(state *SessionState, rowID string) bool {
	if state == nil || state.Find == nil || rowID == "" || !state.Find.Open.Get() {
		return false
	}
	res := state.Find.Result.Get()
	if res.Total == 0 || res.ActiveIndex < 0 || res.ActiveIndex >= len(res.Matches) {
		return false
	}
	return res.Matches[res.ActiveIndex].MessageID == rowID
}

func injectFindMarks(src, query string) string {
	q := strings.TrimSpace(query)
	if src == "" || q == "" {
		return src
	}
	qLow := strings.ToLower(q)
	qASCII := isASCIIString(qLow)
	if _, _, ok := findFirstSubstringFold(src, qLow, qASCII); !ok {
		return src
	}

	var out strings.Builder
	out.Grow(len(src) + 32)
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0
	inMathBlock := false
	mathCloseTok := ""

	lines := strings.Split(src, "\n")
	for li, ln := range lines {
		if li > 0 {
			out.WriteByte('\n')
		}
		trimmed := strings.TrimLeft(ln, " \t")
		if inFence {
			out.WriteString(ln)
			if len(trimmed) >= fenceLen && trimmed[0] == fenceChar {
				cnt := 0
				for cnt < len(trimmed) && trimmed[cnt] == fenceChar {
					cnt++
				}
				if cnt >= fenceLen && strings.TrimSpace(trimmed[cnt:]) == "" {
					inFence = false
				}
			}
			continue
		}
		if inMathBlock {
			out.WriteString(ln)
			if strings.Contains(trimmed, mathCloseTok) {
				inMathBlock = false
				mathCloseTok = ""
			}
			continue
		}
		if len(trimmed) >= 3 && (trimmed[0] == '`' || trimmed[0] == '~') {
			ch := trimmed[0]
			cnt := 0
			for cnt < len(trimmed) && trimmed[cnt] == ch {
				cnt++
			}
			if cnt >= 3 {
				inFence = true
				fenceChar = ch
				fenceLen = cnt
				out.WriteString(ln)
				continue
			}
		}
		if strings.HasPrefix(trimmed, "$$") {
			rest := trimmed[2:]
			if !strings.Contains(rest, "$$") {
				inMathBlock = true
				mathCloseTok = "$$"
				out.WriteString(ln)
				continue
			}
		}
		if strings.HasPrefix(trimmed, `\[`) {
			rest := trimmed[2:]
			if !strings.Contains(rest, `\]`) {
				inMathBlock = true
				mathCloseTok = `\]`
				out.WriteString(ln)
				continue
			}
		}
		writeFindMarkedLine(&out, ln, qLow, qASCII)
	}
	return out.String()
}

func writeFindMarkedLine(out *strings.Builder, line, qLow string, qASCII bool) {
	if _, _, ok := findFirstSubstringFold(line, qLow, qASCII); !ok {
		out.WriteString(line)
		return
	}
	var segStart int
	flushPlain := func(end int) {
		if end <= segStart {
			return
		}
		seg := line[segStart:end]
		_, positions := findAllSubstringsFoldInto(seg, qLow, qASCII, nil)
		if len(positions) == 0 {
			out.WriteString(seg)
			return
		}
		nLen := len(qLow)
		cursor := 0
		for _, pos := range positions {
			if pos < cursor || pos+nLen > len(seg) {
				continue
			}
			out.WriteString(seg[cursor:pos])
			out.WriteString("<mark>")
			out.WriteString(seg[pos : pos+nLen])
			out.WriteString("</mark>")
			cursor = pos + nLen
		}
		out.WriteString(seg[cursor:])
	}

	i := 0
	for i < len(line) {
		switch line[i] {
		case '`':
			flushPlain(i)
			ticks := 0
			for i+ticks < len(line) && line[i+ticks] == '`' {
				ticks++
			}
			closePos := -1
			j := i + ticks
			for j < len(line) {
				if line[j] == '`' {
					c := 0
					for j+c < len(line) && line[j+c] == '`' {
						c++
					}
					if c == ticks {
						closePos = j + c
						break
					}
					j += c
					continue
				}
				j++
			}
			if closePos < 0 {
				out.WriteString(line[i : i+ticks])
				i += ticks
				segStart = i
				continue
			}
			span := line[i:closePos]
			if len(span) > 2*ticks {
				if _, _, matched := findFirstSubstringFold(span[ticks:len(span)-ticks], qLow, qASCII); matched {
					out.WriteString("<mark>")
					out.WriteString(span)
					out.WriteString("</mark>")
				} else {
					out.WriteString(span)
				}
			} else {
				out.WriteString(span)
			}
			i = closePos
			segStart = i
		case '$':
			if end, ok := findInlineMathSpanEnd(line, i); ok {
				flushPlain(i)
				out.WriteString(line[i:end])
				i = end
				segStart = i
				continue
			}
			i++
		case '\\':
			if i+1 < len(line) && (line[i+1] == '(' || line[i+1] == '[') {
				closer := `\)`
				if line[i+1] == '[' {
					closer = `\]`
				}
				if rel := strings.Index(line[i+2:], closer); rel >= 0 {
					flushPlain(i)
					end := i + 2 + rel + 2
					out.WriteString(line[i:end])
					i = end
					segStart = i
					continue
				}
			}
			i++
		case '<':
			if closeIdx := strings.IndexByte(line[i+1:], '>'); closeIdx >= 0 {
				flushPlain(i)
				end := i + 1 + closeIdx + 1
				out.WriteString(line[i:end])
				i = end
				segStart = i
				continue
			}
			i++
		case ']':
			if i+1 < len(line) && line[i+1] == '(' {
				flushPlain(i + 2)
				depth := 1
				j := i + 2
				for j < len(line) && depth > 0 {
					if line[j] == '\\' && j+1 < len(line) {
						j += 2
						continue
					}
					if line[j] == '(' {
						depth++
					} else if line[j] == ')' {
						depth--
					}
					j++
				}
				out.WriteString(line[i+2 : j])
				i = j
				segStart = i
				continue
			}
			i++
		default:
			i++
		}
	}
	flushPlain(len(line))
}

func renderFindHighlightedText(text, query string, baseStyle s.Attr, highlightBG s.Color) {
	q := strings.TrimSpace(query)
	if q == "" || text == "" {
		ui.Text(text).Style(baseStyle)
		return
	}
	qLow := strings.ToLower(q)
	qASCII := isASCIIString(qLow)
	_, positions := findAllSubstringsFoldInto(text, qLow, qASCII, nil)
	if len(positions) == 0 {
		ui.Text(text).Style(baseStyle)
		return
	}
	nLen := len(qLow)
	spans := make([]ui.Span, 0, len(positions)*2+1)
	cursor := 0
	hlStyle := s.Of(s.Background(highlightBG), s.Radius(2))
	for _, pos := range positions {
		if pos < cursor || pos+nLen > len(text) {
			continue
		}
		if pos > cursor {
			spans = append(spans, ui.Span{Text: text[cursor:pos]})
		}
		spans = append(spans, ui.Span{Text: text[pos : pos+nLen], Style: hlStyle})
		cursor = pos + nLen
	}
	if cursor < len(text) {
		spans = append(spans, ui.Span{Text: text[cursor:]})
	}
	ui.Spans(spans).Style(baseStyle)
}

type taskToggleAction interface {
	ToggleTask(rowID string, line int, checked bool)
}

type promptSendAction interface {
	SendPrompt(prompt string)
}

type FollowUpChip struct {
	Label  string
	Prompt string
}

func SplitCarouselSlides(src string) []string {
	if strings.TrimSpace(src) == "" {
		return nil
	}
	var slides []string
	var cur strings.Builder
	flush := func() {
		if trimmed := strings.TrimSpace(cur.String()); trimmed != "" {
			slides = append(slides, trimmed)
		}
		cur.Reset()
	}
	for _, rawLine := range strings.Split(src, "\n") {
		line := strings.TrimSuffix(rawLine, "\r")
		if strings.EqualFold(strings.TrimSpace(line), "<!-- slide -->") {
			flush()
			continue
		}
		if cur.Len() > 0 {
			cur.WriteByte('\n')
		}
		cur.WriteString(line)
	}
	flush()
	return slides
}

// ParseFollowUpDirectives extracts :followup[Label]{prompt="..."} chips and strips them from src.
func ParseFollowUpDirectives(src string) (string, []FollowUpChip) {
	if !strings.Contains(src, ":followup[") {
		return src, nil
	}
	var out strings.Builder
	var chips []FollowUpChip
	i := 0
	for i < len(src) {
		rel := strings.Index(src[i:], ":followup[")
		if rel < 0 {
			out.WriteString(src[i:])
			break
		}
		out.WriteString(src[i : i+rel])
		pos := i + rel + len(":followup[")
		labelEnd := strings.IndexByte(src[pos:], ']')
		if labelEnd < 0 {
			out.WriteString(src[i+rel:])
			break
		}
		label := strings.TrimSpace(src[pos : pos+labelEnd])
		next := pos + labelEnd + 1
		prompt := label
		if next < len(src) && src[next] == '{' {
			if val, endPos, ok := parseFollowUpAttrBlock(src, next); ok {
				if val != "" {
					prompt = val
				}
				next = endPos
			}
		}
		if label != "" {
			chips = append(chips, FollowUpChip{Label: label, Prompt: prompt})
		}
		i = next
	}
	return strings.TrimSpace(out.String()), chips
}

func parseFollowUpAttrBlock(src string, start int) (string, int, bool) {
	if start >= len(src) || src[start] != '{' {
		return "", start, false
	}
	i := start + 1
	inQuote := byte(0)
	for i < len(src) {
		ch := src[i]
		if inQuote != 0 {
			if ch == '\\' && i+1 < len(src) {
				i += 2
				continue
			}
			if ch == inQuote {
				inQuote = 0
			}
			i++
			continue
		}
		if ch == '"' || ch == '\'' {
			inQuote = ch
			i++
			continue
		}
		if ch == '}' {
			body := strings.TrimSpace(src[start+1 : i])
			return extractFollowUpPromptValue(body), i + 1, true
		}
		i++
	}
	return "", start, false
}

func extractFollowUpPromptValue(body string) string {
	low := strings.ToLower(body)
	idx := strings.Index(low, "prompt=")
	if idx < 0 {
		return ""
	}
	rest := strings.TrimSpace(body[idx+len("prompt="):])
	if rest == "" {
		return ""
	}
	if rest[0] == '"' || rest[0] == '\'' {
		q := rest[0]
		var b strings.Builder
		for i := 1; i < len(rest); i++ {
			if rest[i] == '\\' && i+1 < len(rest) {
				b.WriteByte(rest[i+1])
				i++
				continue
			}
			if rest[i] == q {
				break
			}
			b.WriteByte(rest[i])
		}
		return strings.TrimSpace(b.String())
	}
	if sp := strings.IndexAny(rest, " \t"); sp >= 0 {
		return strings.TrimSpace(rest[:sp])
	}
	return strings.TrimSpace(rest)
}

// ToggleMarkdownTaskLine toggles the 1-based task checkbox line in src.
func ToggleMarkdownTaskLine(src string, line int, checked bool) string {
	if line < 1 || src == "" {
		return src
	}
	lines := strings.Split(src, "\n")
	if line > len(lines) {
		return src
	}
	idx := line - 1
	ln := lines[idx]
	want := "[ ]"
	if checked {
		want = "[x]"
	}
	for _, old := range []string{"[ ]", "[x]", "[X]"} {
		if pos := strings.Index(ln, old); pos >= 0 {
			lines[idx] = ln[:pos] + want + ln[pos+len(old):]
			return strings.Join(lines, "\n")
		}
	}
	return src
}

func buildChatTaskHandler(opts *markdown.Options, actions ChatActions) func(line int, checked bool) {
	return func(line int, checked bool) {
		st := lookupMarkdownLightboxState(opts)
		rowID := lookupMarkdownRowID(opts)
		if st != nil && rowID != "" {
			if row := st.Row(rowID); row != nil && row.Text != nil {
				cur := row.Text.Peek()
				if next := ToggleMarkdownTaskLine(cur, line, checked); next != cur {
					row.Text.Set(next)
				}
			}
		}
		if tt, ok := actions.(taskToggleAction); ok {
			tt.ToggleTask(rowID, line, checked)
		}
		if st != nil && st.OnTaskToggle != nil {
			st.OnTaskToggle(rowID, line, checked)
		}
	}
}

func buildChatBlockHandler(
	t kit.Tokens,
	opts *markdown.Options,
	actions ChatActions,
	cache *ImageLRU,
	loadImage func(url string) (ui.ImageSource, error),
) func(d *parser.Document, i int) bool {
	return func(d *parser.Document, i int) bool {
		if d == nil {
			return false
		}
		b := d.Block(i)
		switch b.Kind {
		case parser.Table:
			return renderChatMarkdownTable(t, opts, d, i)
		case parser.Quote:
			if b.Alert != parser.NoAlert {
				return renderChatAlertBlock(t, opts, actions, cache, loadImage, d, i)
			}
			return false
		case parser.Paragraph:
			if renderChatFollowUpBlock(t, opts, actions, d, i) {
				return true
			}
			return renderChatMarkdownImageBlock(t, opts, cache, loadImage, d, i)
		default:
			return false
		}
	}
}

func alertStyleForKind(ct chatTokens, a parser.Alert) (s.Color, string) {
	switch a {
	case parser.AlertTip:
		return ct.SuccessInk, icons.Zap
	case parser.AlertImportant:
		p := ct.Tokens.Palette
		bg := p.Surface1
		if bg.A == 0 {
			bg = p.Raw.Background
		}
		col := kit.Color(theme.ForegroundColorWithMinimumContrast(p.Raw.ANSI.Normal.Magenta, bg, theme.MinContrastText))
		return col, icons.CheckCircle
	case parser.AlertWarning:
		return ct.WarnInk, icons.AlertTriangle
	case parser.AlertCaution:
		return ct.ErrorInk, icons.ShieldAlert
	default:
		return ct.LinkInk, icons.Info
	}
}

func extractAlertBodyMarkdown(d *parser.Document, i int) string {
	b := d.Block(i)
	src := d.Source()
	if b.Start < 0 || b.End > len(src) || b.Start >= b.End {
		return ""
	}
	raw := src[b.Start:b.End]
	lines := strings.Split(raw, "\n")
	out := make([]string, 0, len(lines))
	skippedMarker := false
	for _, ln := range lines {
		ln = strings.TrimSuffix(ln, "\r")
		trimmed := strings.TrimLeft(ln, " \t")
		if strings.HasPrefix(trimmed, ">") {
			trimmed = strings.TrimPrefix(trimmed, ">")
			if strings.HasPrefix(trimmed, " ") {
				trimmed = trimmed[1:]
			}
		}
		if !skippedMarker {
			cand := strings.TrimSpace(trimmed)
			if strings.HasPrefix(cand, "[!") && strings.HasSuffix(cand, "]") {
				skippedMarker = true
				continue
			}
		}
		out = append(out, trimmed)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func renderChatAlertBlock(
	t kit.Tokens,
	opts *markdown.Options,
	actions ChatActions,
	cache *ImageLRU,
	loadImage func(url string) (ui.ImageSource, error),
	d *parser.Document,
	i int,
) bool {
	b := d.Block(i)
	if b.Alert == parser.NoAlert {
		return false
	}
	ct := resolveChatTokens(t, currentMarkdownScale(opts, DefaultFontScale))
	accent, iconName := alertStyleForKind(ct, b.Alert)
	bodyMD := extractAlertBodyMarkdown(d, i)

	innerOpts := cloneMarkdownOptions(opts)
	if innerOpts != nil {
		registerChatMarkdownMeta(innerOpts, currentMarkdownScale(opts, DefaultFontScale))
		if st := lookupMarkdownLightboxState(opts); st != nil {
			BindChatMarkdownLightbox(innerOpts, st)
		}
		bindMarkdownImageLoader(innerOpts, cache, loadImage)
		innerOpts.Block = buildChatBlockHandler(t, innerOpts, actions, cache, loadImage)
	}

	tintAlpha := float32(0.08)
	if ct.IsLight {
		tintAlpha = 0.06
	}
	ui.Row().Role(ui.RoleRegion).Label("Alert "+b.Alert.String()).Style(
		s.Width(s.Fill),
		s.Align(s.Stretch),
		s.Radius(ChatRadiusMD),
		s.Background(accent.Alpha(tintAlpha)),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(accent.Alpha(0.28)),
		s.Overflow(s.Clip),
	).Children(func() {
		ui.Box().Style(
			s.Width(3),
			s.Background(accent),
			s.NoShrink(true),
		)
		ui.Column().Style(
			s.Grow(1),
			s.MinWidth(0),
			s.Gap(4),
			s.Padding(10, 12),
		).Children(func() {
			ui.Row().Style(
				s.Align(s.Center),
				s.Gap(6),
				s.TextColor(accent),
			).Children(func() {
				icons.Render(iconName, 14)
				ui.Text(b.Alert.String()).Style(
					ct.sansStyle(ct.UISize, s.Semibold),
					s.TextColor(accent),
					s.NoWrap(true),
				)
			})
			if bodyMD != "" {
				markdown.View(bodyMD, innerOpts).Style(s.Width(s.Fill))
			}
		})
	})
	return true
}

func dispatchFollowUpPrompt(opts *markdown.Options, actions ChatActions, prompt string) {
	st := lookupMarkdownLightboxState(opts)
	if st != nil && st.OnFollowUp != nil {
		st.OnFollowUp(prompt)
		return
	}
	if cb, ok := actions.(*CallbackActions); ok {
		if cb.OnSendPrompt != nil {
			cb.OnSendPrompt(prompt)
			return
		}
		if cb.OnSend != nil {
			cb.Send(SendPayload{Text: prompt})
			return
		}
		if st != nil && st.Draft != nil {
			st.Draft.Set(prompt)
		}
		return
	}
	if ps, ok := actions.(promptSendAction); ok {
		ps.SendPrompt(prompt)
		return
	}
	if actions != nil {
		actions.Send(SendPayload{Text: prompt})
		return
	}
	if st != nil && st.Draft != nil {
		st.Draft.Set(prompt)
	}
}

func renderChatFollowUpBlock(
	t kit.Tokens,
	opts *markdown.Options,
	actions ChatActions,
	d *parser.Document,
	i int,
) bool {
	b := d.Block(i)
	src := d.Source()
	if b.Start < 0 || b.End > len(src) || b.Start >= b.End {
		return false
	}
	raw := src[b.Start:b.End]
	if !strings.Contains(raw, ":followup[") {
		return false
	}
	cleaned, chips := ParseFollowUpDirectives(raw)
	if len(chips) == 0 {
		return false
	}

	ct := resolveChatTokens(t, currentMarkdownScale(opts, DefaultFontScale))
	ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
		if cleaned != "" {
			proseOpts := cloneMarkdownOptions(opts)
			if proseOpts != nil {
				proseOpts.Block = nil
				registerChatMarkdownMeta(proseOpts, currentMarkdownScale(opts, DefaultFontScale))
				if st := lookupMarkdownLightboxState(opts); st != nil {
					BindChatMarkdownLightbox(proseOpts, st)
				}
			}
			markdown.View(cleaned, proseOpts).Style(s.Width(s.Fill))
		}
		ui.Row().Role(ui.RoleGroup).Label("Follow-up suggestions").Style(
			s.Width(s.Fill),
			s.Wrap(true),
			s.Gap(6),
			s.Align(s.Center),
		).Children(func() {
			for _, item := range chips {
				chip := item
				btn := ui.ButtonBase().Label(chip.Label).Style(
					s.Height(28),
					s.Padding(0, 10),
					s.Gap(6),
					s.Radius(kit.RadiusMD),
					s.Background(ct.CodeBG),
					s.BorderWidth(ct.BorderWidth),
					s.BorderColor(ct.HairlineStrong),
					s.TextColor(ct.StrongInk),
					s.Align(s.Center),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(ct.ActiveBG), s.BorderColor(ct.LinkInk)),
					kit.ButtonPressMotion(),
				)
				btn.OnClick(func() {
					dispatchFollowUpPrompt(opts, actions, chip.Prompt)
				})
				btn.Children(func() {
					ui.Text(chip.Label).Style(
						ct.sansStyle(ct.CaptionSize, s.Medium),
						s.TextColor(ct.StrongInk),
						s.NoWrap(true),
					)
					ui.Box().Style(s.TextColor(ct.MutedInk), s.NoShrink(true)).Children(func() {
						icons.Render(icons.ArrowUpRight, 12)
					})
				})
			}
		})
	})
	return true
}

type BodySegmentKind uint8

const (
	BodySegmentMarkdown BodySegmentKind = iota
	BodySegmentOpenUI
	BodySegmentOpenUIPatch
)

type BodySegment struct {
	Kind     BodySegmentKind
	Text     string
	TargetID string
	Closed   bool
}

func parseOpenUIPatchTarget(info string) string {
	for _, tok := range strings.Fields(info) {
		if len(tok) <= len("target=") || !strings.EqualFold(tok[:len("target=")], "target=") {
			continue
		}
		val := strings.TrimSpace(tok[len("target="):])
		if len(val) >= 2 &&
			((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = strings.TrimSpace(val[1 : len(val)-1])
		}
		if val != "" {
			return val
		}
	}
	return ""
}

func parseBacktickFence(line string) (ticks int, rest string, ok bool) {
	trimmed := strings.TrimLeft(line, " \t")
	for ticks < len(trimmed) && trimmed[ticks] == '`' {
		ticks++
	}
	if ticks < 3 {
		return 0, "", false
	}
	rest = trimmed[ticks:]
	if strings.Contains(rest, "```") {
		return 0, "", false
	}
	return ticks, rest, true
}

func advanceOpenUIQuote(line string, quote byte) byte {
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

func containsOpenUILowerASCII(s string) bool {
	const needle = "openui"
	n := len(s)
	if n < len(needle) {
		return false
	}
	limit := n - len(needle)
	for i := 0; i <= limit; i++ {
		c := s[i]
		if c != 'o' && c != 'O' {
			continue
		}
		if (s[i+1]|0x20) == 'p' &&
			(s[i+2]|0x20) == 'e' &&
			(s[i+3]|0x20) == 'n' &&
			(s[i+4]|0x20) == 'u' &&
			(s[i+5]|0x20) == 'i' {
			return true
		}
	}
	return false
}

// SplitOpenUISegments splits raw around fenced ```openui and ```openui-patch blocks (ignoring ```openui-js).
func SplitOpenUISegments(raw string) []BodySegment {
	if !strings.Contains(raw, "```") {
		if raw == "" {
			return nil
		}
		return []BodySegment{{Kind: BodySegmentMarkdown, Text: raw}}
	}
	norm := raw
	if strings.Contains(norm, "\r\n") {
		norm = strings.ReplaceAll(norm, "\r\n", "\n")
	}
	if !containsOpenUIFence(norm) {
		trimmed := strings.TrimSpace(norm)
		if trimmed == "" {
			return nil
		}
		return []BodySegment{{Kind: BodySegmentMarkdown, Text: trimmed}}
	}

	var segs []BodySegment
	inOpenUI := false
	openKind := BodySegmentOpenUI
	openTarget := ""
	inOtherFence := false
	openTicks := 0
	otherTicks := 0
	var quote byte

	segStart := -1
	segEnd := 0
	var ouiBuf strings.Builder
	useOUIBuf := false

	flushRange := func(kind BodySegmentKind, targetID string, closed bool) {
		if kind == BodySegmentOpenUI && useOUIBuf {
			joined := strings.TrimSpace(ouiBuf.String())
			ouiBuf.Reset()
			useOUIBuf = false
			if joined != "" {
				segs = append(segs, BodySegment{Kind: kind, Text: joined, Closed: closed})
			}
			return
		}
		if segStart < 0 {
			return
		}
		joined := strings.TrimSpace(norm[segStart:segEnd])
		segStart = -1
		if joined != "" {
			segs = append(segs, BodySegment{Kind: kind, Text: joined, TargetID: targetID, Closed: closed})
		}
	}

	addRange := func(start, end int) {
		if segStart < 0 {
			segStart = start
		}
		segEnd = end
	}

	for pos := 0; pos <= len(norm); {
		nl := strings.IndexByte(norm[pos:], '\n')
		var lineEnd int
		if nl < 0 {
			lineEnd = len(norm)
		} else {
			lineEnd = pos + nl
		}
		ln := norm[pos:lineEnd]

		if inOpenUI {
			if quote == 0 {
				if ticks, rest, ok := parseBacktickFence(ln); ok && ticks >= openTicks && strings.TrimSpace(rest) == "" {
					inOpenUI = false
					openTicks = 0
					flushRange(openKind, openTarget, true)
					openTarget = ""
					goto nextLine
				}
			}
			if useOUIBuf {
				if ouiBuf.Len() > 0 {
					ouiBuf.WriteByte('\n')
				}
				ouiBuf.WriteString(ln)
			} else {
				addRange(pos, lineEnd)
			}
			quote = advanceOpenUIQuote(ln, quote)
		} else if inOtherFence {
			addRange(pos, lineEnd)
			if ticks, rest, ok := parseBacktickFence(ln); ok && ticks >= otherTicks && strings.TrimSpace(rest) == "" {
				inOtherFence = false
				otherTicks = 0
			}
		} else if ticks, rest, ok := parseBacktickFence(ln); ok {
			restTrim := strings.TrimSpace(rest)
			tag := restTrim
			tail := ""
			if sp := strings.IndexAny(restTrim, " \t"); sp >= 0 {
				tag = restTrim[:sp]
				tail = strings.TrimSpace(restTrim[sp+1:])
			}
			if strings.EqualFold(tag, "openui") {
				flushRange(BodySegmentMarkdown, "", false)
				inOpenUI = true
				openKind = BodySegmentOpenUI
				openTarget = ""
				openTicks = ticks
				quote = 0
				if tail != "" {
					useOUIBuf = true
					ouiBuf.Reset()
					ouiBuf.WriteString(tail)
					quote = advanceOpenUIQuote(tail, 0)
				}
			} else if strings.EqualFold(tag, "openui-patch") {
				flushRange(BodySegmentMarkdown, "", false)
				inOpenUI = true
				openKind = BodySegmentOpenUIPatch
				openTarget = parseOpenUIPatchTarget(tail)
				openTicks = ticks
				quote = 0
			} else {
				inOtherFence = true
				otherTicks = ticks
				addRange(pos, lineEnd)
			}
		} else {
			addRange(pos, lineEnd)
		}

	nextLine:
		if nl < 0 {
			break
		}
		pos = lineEnd + 1
	}
	if inOpenUI {
		flushRange(openKind, openTarget, false)
	} else {
		flushRange(BodySegmentMarkdown, "", false)
	}
	return segs
}

func containsOpenUIFence(raw string) bool {
	if !strings.Contains(raw, "```") || !containsOpenUILowerASCII(raw) {
		return false
	}
	inOpenUI := false
	inOtherFence := false
	openTicks := 0
	otherTicks := 0
	var quote byte

	for pos := 0; ; {
		nl := strings.IndexByte(raw[pos:], '\n')
		var ln string
		if nl < 0 {
			ln = raw[pos:]
		} else {
			ln = raw[pos : pos+nl]
		}
		if len(ln) > 0 && ln[len(ln)-1] == '\r' {
			ln = ln[:len(ln)-1]
		}

		if inOpenUI {
			if quote == 0 {
				if ticks, rest, ok := parseBacktickFence(ln); ok && ticks >= openTicks && strings.TrimSpace(rest) == "" {
					inOpenUI = false
					openTicks = 0
					goto nextLine
				}
			}
			if strings.TrimSpace(ln) != "" {
				return true
			}
			quote = advanceOpenUIQuote(ln, quote)
		} else if inOtherFence {
			if ticks, rest, ok := parseBacktickFence(ln); ok && ticks >= otherTicks && strings.TrimSpace(rest) == "" {
				inOtherFence = false
				otherTicks = 0
			}
		} else if ticks, rest, ok := parseBacktickFence(ln); ok {
			restTrim := strings.TrimSpace(rest)
			tag := restTrim
			tail := ""
			if sp := strings.IndexAny(restTrim, " \t"); sp >= 0 {
				tag = restTrim[:sp]
				tail = strings.TrimSpace(restTrim[sp+1:])
			}
			if strings.EqualFold(tag, "openui") {
				if tail != "" {
					return true
				}
				inOpenUI = true
				openTicks = ticks
				quote = 0
			} else if strings.EqualFold(tag, "openui-patch") {
				inOpenUI = true
				openTicks = ticks
				quote = 0
			} else {
				inOtherFence = true
				otherTicks = ticks
			}
		}

	nextLine:
		if nl < 0 {
			break
		}
		pos += nl + 1
	}
	return false
}

func RenderMarkdownBody(t kit.Tokens, opts *markdown.Options, row *MessageRow) {
	RenderMessageContent(t, opts, nil, row)
}

func openUILightboxHandler(state *SessionState) func(title string, doc *ui.SVG, rawPNG []byte, w, h float32) {
	if state == nil {
		return nil
	}
	return func(title string, doc *ui.SVG, rawPNG []byte, w, h float32) {
		state.OpenLightbox(&LightboxImage{
			Title:    title,
			Source:   doc,
			RawPNG:   rawPNG,
			NaturalW: w,
			NaturalH: h,
		})
	}
}

func formatQuoteAnnotateDraft(anchor, snippet, note string) string {
	header := strings.TrimSpace(snippet)
	if a := strings.TrimSpace(anchor); a != "" {
		if header != "" {
			header = "[" + a + "] " + header
		} else {
			header = "[" + a + "]"
		}
	}
	var b strings.Builder
	if header != "" {
		b.WriteString("> ")
		b.WriteString(header)
	}
	if n := strings.TrimSpace(note); n != "" {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(n)
	}
	return b.String()
}

func openUIQuoteAnnotateHandler(state *SessionState) func(anchor, snippet, note string) {
	if state == nil {
		return nil
	}
	return func(anchor, snippet, note string) {
		if state.OnQuoteAnnotate != nil {
			state.OnQuoteAnnotate(anchor, snippet, note)
			return
		}
		if state.Draft == nil {
			return
		}
		block := formatQuoteAnnotateDraft(anchor, snippet, note)
		if block == "" {
			return
		}
		cur := strings.TrimRight(state.Draft.String(), "\n")
		if cur == "" {
			state.Draft.Set(block)
			return
		}
		state.Draft.Set(cur + "\n\n" + block)
	}
}

func openUIOpenCanvasHandler(state *SessionState) func(surfaceID, title, openuiSource string) {
	if state == nil {
		return nil
	}
	return func(surfaceID, title, openuiSource string) {
		state.OpenCanvas(surfaceID, title, openuiSource)
		if state.OnCanvasPersistOpen != nil {
			state.OnCanvasPersistOpen(surfaceID, title, openuiSource)
		}
	}
}

func openUINotDrawnHandler(state *SessionState, surfaceID, sourceText string) func(diagnostics []openui.Diagnostic) {
	if state == nil || state.OnReportNotDrawn == nil {
		return nil
	}
	return func(diagnostics []openui.Diagnostic) {
		state.reportOpenUINotDrawn(surfaceID, sourceText, diagnostics)
	}
}

func openUISurfaceID(row *MessageRow, slot int) string {
	prefix := "openui"
	if row != nil && row.ID != "" {
		prefix = row.ID + ":openui"
	}
	if slot < 0 {
		return prefix
	}
	return prefix + ":" + strconv.Itoa(slot)
}

func renderOpenUIDoc(
	t kit.Tokens,
	state *SessionState,
	doc *openui.Document,
	row *MessageRow,
	slot int,
	sourceText string,
	onAction func(openui.ActionEvent),
	onBeforeToggle func(),
) {
	surfaceID := openUISurfaceID(row, slot)
	if doc == nil || doc.Root == nil {
		if doc != nil && !doc.Streaming && state != nil {
			state.reportOpenUINotDrawn(surfaceID, sourceText, doc.Errors)
		}
		return
	}
	if state != nil {
		state.clearOpenUINotDrawn(surfaceID)
	}
	var hostPaused ui.Reader[bool]
	var livePolicy ui.Reader[openui.LivePolicy]
	var toolHandler openui.ToolHandlerCtx
	if state != nil && state.EnableOpenUI {
		hostPaused = state.OpenUIHostPaused
		livePolicy = state.OpenUILivePolicy
		toolHandler = state.OpenUIToolHandler
	}
	openui.RenderDocument(openui.RenderProps{
		Tokens:            t,
		Doc:               doc,
		Runtime:           row.openuiRuntime(slot, toolHandler),
		HostPaused:        hostPaused,
		Policy:            livePolicy,
		OnAction:          onAction,
		OnBeforeToggle:    onBeforeToggle,
		OnPreviewLightbox: openUILightboxHandler(state),
		OnQuoteAnnotate:   openUIQuoteAnnotateHandler(state),
		OnOpenCanvas:      openUIOpenCanvasHandler(state),
		OnReportNotDrawn:  openUINotDrawnHandler(state, surfaceID, sourceText),
		SourceText:        sourceText,
		SurfaceID:         surfaceID,
	})
}

func renderOpenUIPatchBlock(
	t kit.Tokens,
	state *SessionState,
	scale int,
	targetID, patchText string,
	streaming, closed bool,
) {
	ct := resolveChatTokens(t, scale)
	applied := !streaming && closed && state != nil && state.EnableOpenUI && state.OnOpenUIPatchFence != nil
	label := "OpenUI patch"
	if targetID != "" {
		label = "OpenUI patch " + targetID
	}
	heading := t.T(i18n.KeyChatCanvasTitle)
	if !applied && !streaming {
		heading = "openui-patch"
	}
	if targetID != "" {
		heading += " · " + targetID
	}
	ui.Column().Role(ui.RoleGroup).Label(label).Style(
		s.Width(s.Fill),
		s.Background(ct.CodeBG),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(ct.HairlineSubtle),
		s.Radius(ChatRadiusMD),
		s.Padding(8, 10),
		s.Gap(6),
	).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			if streaming {
				renderActivitySpinner(13, ct.MutedInk, ct.HairlineSubtle)
			} else if applied {
				ui.Box().Style(s.TextColor(ct.SuccessInk), s.NoShrink(true)).Children(func() {
					icons.Render(icons.CheckCircle, 13)
				})
			} else {
				ui.Box().Style(s.TextColor(ct.MutedInk), s.NoShrink(true)).Children(func() {
					icons.Render(icons.CodeFile, 13)
				})
			}
			ui.Text(heading).Style(
				ct.sansStyle(ct.CaptionSize, s.Medium),
				s.TextColor(ct.StrongInk),
				s.SingleLine(true),
				s.Grow(1),
				s.MinWidth(0),
			)
		})
		if strings.TrimSpace(patchText) != "" {
			ui.Text(patchText).Style(
				ct.monoStyle(ct.CodeSize),
				s.TextColor(ct.BodyInk),
				s.Width(s.Fill),
			)
		}
	})
}

var chatOpenUILib = sync.OnceValue(openui.DefaultNeoWarpLibrary)

type streamSegmentSlot struct {
	index    int
	kind     BodySegmentKind
	ouiSlot  int
	targetID string
}

func renderStaticMarkdownOnly(t kit.Tokens, scale int, opts *markdown.Options, raw, findQ string) {
	if raw == "" {
		return
	}
	updateMarkdownScale(t, opts, scale)
	for _, seg := range declarative.DowngradeOversizeMarkdown(raw, DefaultOversizeParagraphBytes) {
		if seg.Kind == declarative.SegmentPlainDowngraded {
			renderDowngradedBlock(t, scale, seg)
		} else {
			txt := seg.Text
			if findQ != "" {
				txt = injectFindMarks(txt, findQ)
			}
			markdown.View(txt, opts).Style(s.Width(s.Fill))
		}
	}
}

func renderStaticMessageSegments(
	t kit.Tokens,
	state *SessionState,
	scale int,
	opts *markdown.Options,
	row *MessageRow,
	raw, findQ string,
	onOpenUI func(openui.ActionEvent),
	onBeforeToggle func(),
) {
	if raw == "" {
		return
	}
	updateMarkdownScale(t, opts, scale)
	st := scaledChatTokens(t, scale)
	lib := chatOpenUILib()
	ouiIdx := 0
	for _, bseg := range SplitOpenUISegments(raw) {
		if bseg.Kind == BodySegmentOpenUI {
			slot := ouiIdx
			ouiIdx++
			doc := openui.ParseBatch(lib, bseg.Text)
			renderOpenUIDoc(st, state, doc, row, slot, bseg.Text, onOpenUI, onBeforeToggle)
			continue
		}
		if bseg.Kind == BodySegmentOpenUIPatch {
			renderOpenUIPatchBlock(t, state, scale, bseg.TargetID, bseg.Text, false, bseg.Closed)
			continue
		}
		renderStaticMarkdownOnly(t, scale, opts, bseg.Text, findQ)
	}
}

func renderOpenUIStreamingSkeleton(t kit.Tokens, scale int) {
	ct := resolveChatTokens(t, scale)
	ui.Row().Role(ui.RoleStatus).Label("OpenUI streaming skeleton").Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(12, 14),
		s.Radius(ChatRadiusMD),
		s.Background(ct.CodeBG),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(ct.HairlineSubtle),
	).Children(func() {
		renderActivitySpinner(14, ct.MutedInk, ct.HairlineSubtle)
		ui.Text(t.T(i18n.KeyChatOpenuiStreaming)).Style(
			ct.sansStyle(ct.UISize, s.Regular),
			s.TextColor(ct.MutedInk),
			s.SingleLine(true),
		)
	})
}

func renderScaledMarkdownStream[V ui.StringValue, D ui.BoolValue](
	t kit.Tokens,
	scaleSig *ui.Signal[int],
	opts *markdown.Options,
	src V,
	done D,
) {
	if scaleSig == nil {
		markdown.Stream(src, done, opts).Style(s.Width(s.Fill))
		return
	}
	ui.Dynamic(func() {
		scale := scaleSig.Get()
		updateMarkdownScale(t, opts, scale)
		markdown.Stream(src, done, opts).Style(s.Width(s.Fill))
	})
}

func renderStreamingOpenUISegments(
	t kit.Tokens,
	state *SessionState,
	scaleSig *ui.Signal[int],
	opts *markdown.Options,
	row *MessageRow,
	onOpenUI func(openui.ActionEvent),
	onBeforeToggle func(),
) {
	parsedSegs := ui.NewMemoFunc(func() []BodySegment {
		return SplitOpenUISegments(row.Text.Get())
	}, slices.Equal)

	slots := ui.NewMemoFunc(func() []streamSegmentSlot {
		segs := parsedSegs.Get()
		out := make([]streamSegmentSlot, 0, len(segs))
		ouiIdx := 0
		for i, seg := range segs {
			slot := -1
			if seg.Kind == BodySegmentOpenUI {
				slot = ouiIdx
				ouiIdx++
			}
			out = append(out, streamSegmentSlot{index: i, kind: seg.Kind, ouiSlot: slot, targetID: seg.TargetID})
		}
		return out
	}, slices.Equal)

	ui.For(slots, func(sl streamSegmentSlot) streamSegmentSlot { return sl }, func(sl streamSegmentSlot) {
		segText := ui.NewMemo(func() string {
			segs := parsedSegs.Get()
			if sl.index < len(segs) {
				return segs[sl.index].Text
			}
			return ""
		})
		if sl.kind == BodySegmentOpenUIPatch {
			ui.Dynamic(func() {
				scale := DefaultFontScale
				if scaleSig != nil {
					scale = scaleSig.Get()
				}
				renderOpenUIPatchBlock(t, state, scale, sl.targetID, segText.Get(), true, false)
			})
			return
		}
		if sl.kind == BodySegmentOpenUI {
			rt := row.openuiRuntime(sl.ouiSlot, state.activeOpenUIToolHandler())
			sp := openui.NewStreamParser(chatOpenUILib())
			var prevTxt string

			feed := func(txt string) *openui.Document {
				if txt == "" {
					prevTxt = ""
					return nil
				}
				var doc *openui.Document
				if prevTxt != "" && strings.HasPrefix(txt, prevTxt) {
					delta := txt[len(prevTxt):]
					if delta == "" {
						return sp.Snapshot()
					}
					doc = sp.WriteChunk(delta)
				} else {
					sp = openui.NewStreamParser(chatOpenUILib())
					doc = sp.WriteChunk(txt)
				}
				prevTxt = txt
				return doc
			}

			initDoc := feed(segText.Peek())
			prevDoc := initDoc
			hasRoot := ui.NewSignal(initDoc != nil && initDoc.Root != nil)
			c := ui.Current()
			var (
				pendingTxt  string
				hasPending  bool
				cancelFlush func()
			)
			applyText := func(txt string) {
				if txt == prevTxt {
					return
				}
				doc := feed(txt)
				if doc == nil || doc.Root == nil || doc == prevDoc {
					return
				}
				prevDoc = doc
				rt.SyncDocument(doc)
				if !hasRoot.Peek() {
					hasRoot.Set(true)
				}
			}
			flushPending := func() {
				if cancelFlush != nil {
					cancelFlush()
					cancelFlush = nil
				}
				if !hasPending {
					return
				}
				txt := pendingTxt
				hasPending = false
				applyText(txt)
			}
			ui.OnCleanup(func() {
				if cancelFlush != nil {
					cancelFlush()
					cancelFlush = nil
				}
			})

			ui.Watch(segText.Get, func(txt, _ string) {
				if txt == prevTxt {
					return
				}
				if c == nil || row.Done.Peek() || strings.HasSuffix(txt, "\n") || !hasRoot.Peek() {
					pendingTxt = txt
					hasPending = true
					flushPending()
					return
				}
				pendingTxt = txt
				hasPending = true
				if cancelFlush == nil {
					cancelFlush = c.After(openuiStreamCoalesceWindow, flushPending)
				}
			})
			ui.Watch(row.Done.Get, func(done, _ bool) {
				if done {
					flushPending()
					if finalDoc := sp.End(); finalDoc != nil {
						prevDoc = finalDoc
						rt.SyncDocument(finalDoc)
						if finalDoc.Root != nil && !hasRoot.Peek() {
							hasRoot.Set(true)
						}
					}
				}
			})

			ui.Show(hasRoot, func() {
				ui.Dynamic(func() {
					scale := DefaultFontScale
					if scaleSig != nil {
						scale = scaleSig.Get()
					}
					doc := rt.CurrentDocument()
					if doc == nil {
						doc = initDoc
					}
					renderOpenUIDoc(
						scaledChatTokens(t, scale),
						state,
						doc,
						row,
						sl.ouiSlot,
						segText.Peek(),
						onOpenUI,
						onBeforeToggle,
					)
				})
			}, func() {
				ui.Show(row.Streaming, func() {
					ui.Dynamic(func() {
						scale := DefaultFontScale
						if scaleSig != nil {
							scale = scaleSig.Get()
						}
						renderOpenUIStreamingSkeleton(t, scale)
					})
				})
			})
			return
		}
		segDone := ui.NewMemo(func() bool {
			if row.Done.Get() {
				return true
			}
			segs := parsedSegs.Get()
			return sl.index < len(segs)-1
		})
		renderScaledMarkdownStream(t, scaleSig, opts, segText, segDone)
	})
}

func RenderMessageContent(t kit.Tokens, opts *markdown.Options, actions ChatActions, row *MessageRow) {
	renderMessageContentScaled(t, nil, opts, actions, row, true)
}

func renderMessageContentScaled(
	t kit.Tokens,
	state *SessionState,
	opts *markdown.Options,
	actions ChatActions,
	row *MessageRow,
	enableOpenUI bool,
) {
	if row == nil {
		return
	}
	var scaleSig *ui.Signal[int]
	var onBeforeToggle func()
	if state != nil {
		scaleSig = state.FontScale
		onBeforeToggle = state.HoldPlace
	}
	rowOpts := opts
	if opts != nil && (state != nil || row.ID != "") {
		scale := DefaultFontScale
		if scaleSig != nil {
			scale = scaleSig.Peek()
		}
		if state != nil {
			BindChatMarkdownLightbox(opts, state)
		}
		rowOpts = cloneMarkdownOptions(opts)
		registerChatMarkdownMeta(rowOpts, scale)
		if state != nil {
			BindChatMarkdownLightbox(rowOpts, state)
		} else if st := lookupMarkdownLightboxState(opts); st != nil {
			BindChatMarkdownLightbox(rowOpts, st)
		}
		bindMarkdownRowID(rowOpts, row.ID)
		cache, loader := lookupMarkdownImageLoader(opts)
		bindMarkdownImageLoader(rowOpts, cache, loader)
		rowOpts.CodeBlock = func(b *markdown.CodeBlockView) {
			renderChatCodeBlock(t, rowOpts, b, actions, false)
		}
		rowOpts.Code = buildChatCodeFenceHandlers(t, rowOpts, actions)
		rowOpts.Math = func(tex string) {
			renderChatMathBlock(t, rowOpts, tex, false)
		}
		rowOpts.InlineMath = func(tex string, size float32) (markdown.InlineObject, bool) {
			return renderChatInlineMath(t, rowOpts, tex, size, false)
		}
		rowOpts.OnTask = buildChatTaskHandler(rowOpts, actions)
		rowOpts.Block = buildChatBlockHandler(t, rowOpts, actions, cache, loader)
	}
	if !enableOpenUI {
		ui.Show(row.Streaming, func() {
			renderScaledMarkdownStream(t, scaleSig, rowOpts, row.Text, row.Done)
		}, func() {
			ui.Dynamic(func() {
				scale := DefaultFontScale
				if scaleSig != nil {
					scale = scaleSig.Get()
				}
				findQ := activeFindQuery(state)
				renderStaticMarkdownOnly(t, scale, rowOpts, row.Text.Get(), findQ)
			})
		})
		return
	}
	onOpenUI := func(ev openui.ActionEvent) {
		if actions != nil {
			actions.OpenUIAction(row.ID, ev)
		}
	}
	if state != nil {
		type patchFenceWatchState struct {
			streaming bool
			text      string
		}
		ui.Watch(
			func() patchFenceWatchState {
				if row.Streaming.Get() {
					return patchFenceWatchState{streaming: true}
				}
				return patchFenceWatchState{text: row.Text.Get()}
			},
			func(cur, prev patchFenceWatchState) {
				if cur.streaming {
					state.markPatchFenceLive(row.ID, true)
					return
				}
				wasLive := state.markPatchFenceLive(row.ID, false) || prev.streaming
				if !wasLive || cur.text == "" || !containsOpenUIFence(cur.text) {
					return
				}
				patchSlot := 0
				for _, bseg := range SplitOpenUISegments(cur.text) {
					if bseg.Kind != BodySegmentOpenUIPatch {
						continue
					}
					slot := patchSlot
					patchSlot++
					if !bseg.Closed {
						continue
					}
					state.applyOpenUIPatchFence(row.ID, slot, bseg.TargetID, bseg.Text)
				}
			},
		)
	}
	hasStreamingOpenUI := ui.NewMemo(func() bool {
		return row.Streaming.Get() && containsOpenUIFence(row.Text.Get())
	})

	ui.Show(row.Streaming, func() {
		ui.Show(hasStreamingOpenUI, func() {
			renderStreamingOpenUISegments(t, state, scaleSig, rowOpts, row, onOpenUI, onBeforeToggle)
		}, func() {
			renderScaledMarkdownStream(t, scaleSig, rowOpts, row.Text, row.Done)
		})
	}, func() {
		ui.Dynamic(func() {
			scale := DefaultFontScale
			if scaleSig != nil {
				scale = scaleSig.Get()
			}
			updateMarkdownScale(t, opts, scale)
			findQ := activeFindQuery(state)
			activeOpts := rowOpts
			if findQ != "" && activeOpts != nil && activeOpts.Theme != nil {
				ct := resolveChatTokens(t, scale)
				if isActiveFindRow(state, row.ID) {
					activeOpts.Theme.Mark = ct.FindMatchBG.Alpha(0.75)
				} else {
					activeOpts.Theme.Mark = ct.FindMatchBG
				}
			}
			renderStaticMessageSegments(t, state, scale, activeOpts, row, row.Text.Get(), findQ, onOpenUI, onBeforeToggle)
		})
	})

	if row.OpenUISource != nil {
		ui.Dynamic(func() {
			scale := DefaultFontScale
			if scaleSig != nil {
				scale = scaleSig.Get()
			}
			src := strings.TrimSpace(row.OpenUISource.Get())
			if src == "" {
				return
			}
			renderOpenUIDoc(
				scaledChatTokens(t, scale),
				state,
				openui.ParseBatch(chatOpenUILib(), src),
				row,
				-1,
				src,
				onOpenUI,
				onBeforeToggle,
			)
		})
	}
}

func renderDowngradedBlock(t kit.Tokens, scale int, seg declarative.MarkdownSegment) {
	ct := resolveChatTokens(t, scale)
	ui.Column().Style(
		s.Width(s.Fill),
		s.Background(ct.CodeBG),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(ct.HairlineSubtle),
		s.Radius(ChatRadiusMD),
		s.Padding(10, 12),
		s.Gap(6),
	).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(6), s.TextColor(ct.WarnInk)).Children(func() {
			icons.Render(icons.AlertTriangle, 14)
			ui.Text(t.T(i18n.KeyChatPlainTextFallback)).Style(
				ct.sansStyle(ct.CaptionSize, s.Medium),
				s.TextColor(ct.WarnInk),
			)
		})
		ui.Text(seg.Text).Style(
			ct.monoStyle(ct.CodeSize),
			s.TextColor(ct.BodyInk),
			s.Width(s.Fill),
		)
	})
}
