package chat

import (
	"container/list"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/syntax"
)

const (
	// DefaultImageLRUCapacity bounds cached markdown images per chat view.
	DefaultImageLRUCapacity = 64
	// DefaultOversizeParagraphBytes thresholds plain-text downgrade for static rows.
	DefaultOversizeParagraphBytes = 32 << 10
)

type imageLRUEntry struct {
	url string
	src ui.ImageSource
}

// ImageLRU bounds markdown.Options' internal sync.Map image cache by calling
// Options.SetImage(url, nil) on eviction.
type ImageLRU struct {
	mu      sync.Mutex
	cap     int
	opts    *markdown.Options
	order   *list.List
	entries map[string]*list.Element
}

func NewImageLRU(opts *markdown.Options, capacity int) *ImageLRU {
	if capacity <= 0 {
		capacity = DefaultImageLRUCapacity
	}
	return &ImageLRU{
		cap:     capacity,
		opts:    opts,
		order:   list.New(),
		entries: make(map[string]*list.Element, capacity),
	}
}

func (c *ImageLRU) BindOptions(opts *markdown.Options) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.opts = opts
	c.mu.Unlock()
}

// WrapLoadImage wraps an image loader so every decoded URL is tracked in the
// bounded LRU and old URLs are evicted via Options.SetImage(url, nil).
func (c *ImageLRU) WrapLoadImage(
	loader func(url string) (ui.ImageSource, error),
) func(url string) (ui.ImageSource, error) {
	if loader == nil {
		return nil
	}
	return func(url string) (ui.ImageSource, error) {
		src, err := loader(url)
		if err != nil || src == nil {
			return src, err
		}
		c.Put(url, src)
		return src, nil
	}
}

// Put records a decoded image for url, evicting the least-recently used entry
// and releasing its reference inside markdown.Options when over capacity.
func (c *ImageLRU) Put(url string, src ui.ImageSource) []string {
	if c == nil || url == "" || src == nil {
		return nil
	}
	c.mu.Lock()
	var evicted []string
	if elem, ok := c.entries[url]; ok {
		ent := elem.Value.(*imageLRUEntry)
		ent.src = src
		c.order.MoveToFront(elem)
	} else {
		elem := c.order.PushFront(&imageLRUEntry{url: url, src: src})
		c.entries[url] = elem
		for c.order.Len() > c.cap {
			back := c.order.Back()
			if back == nil {
				break
			}
			ent := back.Value.(*imageLRUEntry)
			c.order.Remove(back)
			delete(c.entries, ent.url)
			evicted = append(evicted, ent.url)
		}
	}
	opts := c.opts
	c.mu.Unlock()

	if opts != nil {
		opts.SetImage(url, src)
		for _, oldURL := range evicted {
			opts.SetImage(oldURL, nil)
		}
	}
	return evicted
}

func (c *ImageLRU) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}

// Clear evicts all tracked URLs from markdown.Options.
func (c *ImageLRU) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	urls := make([]string, 0, len(c.entries))
	for u := range c.entries {
		urls = append(urls, u)
	}
	c.order.Init()
	clear(c.entries)
	opts := c.opts
	c.mu.Unlock()

	if opts != nil {
		for _, u := range urls {
			opts.SetImage(u, nil)
		}
	}
}

// DetectInlineCodePath recognizes inline code references like "pkg/foo.go:42"
// and splits them into a file path and optional 1-based line number.
func DetectInlineCodePath(code string) (string, int, bool) {
	raw := strings.TrimSpace(code)
	if raw == "" || strings.ContainsAny(raw, " \t\r\n") {
		return "", 0, false
	}
	pathPart := raw
	lineNum := 0
	if idx := strings.LastIndexByte(raw, ':'); idx > 1 {
		tail := raw[idx+1:]
		if n, err := strconv.Atoi(tail); err == nil && n > 0 {
			lineNum = n
			pathPart = raw[:idx]
			if idx2 := strings.LastIndexByte(pathPart, ':'); idx2 > 1 {
				if n2, err2 := strconv.Atoi(pathPart[idx2+1:]); err2 == nil && n2 > 0 {
					lineNum = n2
					pathPart = pathPart[:idx2]
				}
			}
		}
	}
	ext := filepath.Ext(pathPart)
	if ext == "" || len(ext) > 10 {
		return "", 0, false
	}
	if !strings.ContainsAny(pathPart, `/\`) && !strings.Contains(pathPart, ".") {
		return "", 0, false
	}
	return pathPart, lineNum, true
}

func isRunnableCodeLanguage(lang string) bool {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "sh", "bash", "zsh", "shell", "pwsh", "powershell", "ps1", "cmd", "bat", "fish":
		return true
	default:
		return false
	}
}

func extractCodeBlockFileTarget(info string) (string, int, bool) {
	fields := strings.Fields(info)
	for _, f := range fields[min(1, len(fields)):] {
		cleaned := strings.TrimPrefix(f, "path=")
		cleaned = strings.TrimPrefix(cleaned, "file=")
		cleaned = strings.Trim(cleaned, `"'`)
		if p, ln, ok := DetectInlineCodePath(cleaned); ok {
			return p, ln, true
		}
	}
	return "", 0, false
}

// BuildChatMarkdownOptions constructs *markdown.Options reusing
// declarative.BuildMarkdownTheme, CodeLink, custom CodeBlock actions, and a
// bounded ImageLRU cache.
func BuildChatMarkdownOptions(
	tokens kit.Tokens,
	fontScale int,
	actions ChatActions,
	onCopyFeedback func(string),
) (*markdown.Options, *ImageLRU) {
	return buildChatMarkdownOptionsWithLoader(tokens, fontScale, actions, nil, nil, onCopyFeedback)
}

func buildChatMarkdownOptionsWithLoader(
	tokens kit.Tokens,
	fontScale int,
	actions ChatActions,
	cache *ImageLRU,
	loadImage func(url string) (ui.ImageSource, error),
	onCopyFeedback func(string),
) (*markdown.Options, *ImageLRU) {
	t := kit.ResolveTokensOrDefault(tokens)
	p := t.Palette
	mt := declarative.BuildMarkdownTheme(t)
	scale := float32(ClampFontScale(fontScale)) / 100.0
	mt.FontSize = mt.FontSize * scale
	mt.LineHeight = 1.55
	mt.BlockSpacing = 0.85
	mt.InlineCodeSize = 0.88
	mt.Link = chatAccentText(p, p.Raw.Background)
	mt.Checkbox = kit.AccentFill(p)
	mt.Mark = kit.AccentFill(p).Alpha(0.18)
	mt.CodeBlockBackground = kit.Color(p.Surface1)
	mt.CodeBlockBorder = kit.Color(p.Outline)
	mt.CodeBlockRadius = kit.RadiusMD
	mt.QuoteBarWidth = 2
	mt.CodeColors = buildChatCodeColors(p)

	opts := &markdown.Options{
		Theme:              mt,
		PreserveLineBreaks: true,
		CodeLink: func(code string) (string, bool) {
			p, ln, ok := DetectInlineCodePath(code)
			if !ok {
				return "", false
			}
			if ln > 0 {
				return "neowarp-file:" + p + ":" + strconv.Itoa(ln), true
			}
			return "neowarp-file:" + p, true
		},
		OnLink: func(dest string) {
			if strings.HasPrefix(dest, "neowarp-file:") {
				rest := strings.TrimPrefix(dest, "neowarp-file:")
				p, ln, ok := DetectInlineCodePath(rest)
				if !ok {
					p = rest
				}
				if actions != nil {
					actions.OpenFile(p, ln)
				}
				return
			}
			if c := ui.Current(); c != nil {
				c.OpenURL(dest)
			}
		},
	}
	if cache == nil {
		cache = NewImageLRU(opts, DefaultImageLRUCapacity)
	} else {
		cache.BindOptions(opts)
	}
	if loadImage != nil {
		opts.LoadImage = cache.WrapLoadImage(loadImage)
	}
	opts.CodeBlock = func(b *markdown.CodeBlockView) {
		renderChatCodeBlock(t, b, actions, onCopyFeedback)
	}
	return opts, cache
}

func buildChatCodeColors(p theme.DerivedPalette) *markdown.CodeColors {
	bg := p.Surface1
	legible := func(c theme.RGBA) s.Color {
		return kit.Color(theme.ForegroundColorWithMinimumContrast(c.Solid(), bg, theme.MinContrastText))
	}
	cc := &markdown.CodeColors{
		Text: legible(p.Raw.Foreground),
	}
	cc.Tokens[syntax.TokenKeyword].Color = legible(p.Raw.ANSI.Normal.Magenta)
	cc.Tokens[syntax.TokenOperator].Color = legible(p.Raw.ANSI.Normal.Cyan)
	cc.Tokens[syntax.TokenType].Color = legible(p.Raw.ANSI.Normal.Yellow)
	cc.Tokens[syntax.TokenFunction].Color = legible(p.Raw.ANSI.Normal.Blue)
	cc.Tokens[syntax.TokenMeta].Color = legible(p.Raw.ANSI.Bright.Magenta)
	cc.Tokens[syntax.TokenProperty].Color = legible(p.Raw.ANSI.Bright.Cyan)
	cc.Tokens[syntax.TokenConstant].Color = legible(p.Raw.ANSI.Bright.Blue)
	cc.Tokens[syntax.TokenNumber].Color = legible(p.Raw.ANSI.Bright.Yellow)
	cc.Tokens[syntax.TokenAttribute].Color = legible(p.Raw.ANSI.Normal.Cyan)
	cc.Tokens[syntax.TokenString].Color = legible(p.Raw.ANSI.Normal.Green)
	cc.Tokens[syntax.TokenEscape].Color = legible(p.Raw.ANSI.Bright.Yellow)
	cc.Tokens[syntax.TokenRegexp].Color = legible(p.Raw.ANSI.Bright.Green)
	cc.Tokens[syntax.TokenTag].Color = legible(p.Raw.ANSI.Normal.Red)
	cc.Tokens[syntax.TokenComment].Color = kit.Color(p.TextSub)
	cc.Tokens[syntax.TokenHeading].Color = chatAccentText(p, bg)
	cc.Tokens[syntax.TokenHeading].Bold = true
	cc.Tokens[syntax.TokenLink].Color = chatAccentText(p, bg)
	cc.Tokens[syntax.TokenCode].Color = legible(p.Raw.ANSI.Normal.Green)
	cc.Tokens[syntax.TokenInserted].Color = legible(p.Raw.ANSI.Normal.Green)
	cc.Tokens[syntax.TokenDeleted].Color = legible(p.Raw.ANSI.Normal.Red)
	cc.Tokens[syntax.TokenInvalid].Color = legible(p.StatusError)
	cc.Tokens[syntax.TokenStrong].Bold = true
	cc.Tokens[syntax.TokenEmphasis].Italic = true
	return cc
}

func chatMonoMicroAttrs(t kit.Tokens, text string) s.Attr {
	clean := strings.NewReplacer("\u00b7", " ", "\u2212", "-", "\u2026", "...", "\u2192", "->").Replace(text)
	return kit.MonoMicroAttrs(t, clean)
}

func renderChatCodeBlock(
	t kit.Tokens,
	b *markdown.CodeBlockView,
	actions ChatActions,
	onCopyFeedback func(string),
) {
	p := t.Palette
	c := ui.Current()
	copied := ui.NewSignal(false)
	var cancel func()
	ui.OnCleanup(func() {
		if cancel != nil {
			cancel()
		}
	})

	filePath, fileLine, hasFile := extractCodeBlockFileTarget(b.Info)
	langLabel := strings.TrimSpace(b.Language)
	if langLabel == "" {
		langLabel = "code"
	}

	box := ui.Column().Role(ui.RoleGroup).Label("Code block " + langLabel).Style(
		chatSurfaceAttrs(
			t,
			kit.Color(p.Surface1),
			kit.Color(p.Outline),
			kit.RadiusMD,
			s.Width(s.Fill),
			s.Overflow(s.Clip),
		)...,
	)
	box.Children(func() {
		ui.Row().Style(
			headerBarAttrs(
				t,
				kit.Color(p.Surface2),
				kit.Color(p.Outline),
				s.Gap(6),
				s.Padding(4, 10),
			)...,
		).Children(func() {
			kit.MicroLabel(t, langLabel, s.SingleLine(true))
			if hasFile {
				ui.Text(filePath).Style(
					chatMonoMicroAttrs(t, filePath),
					s.TextColor(kit.Color(p.TextSub)),
					s.SingleLine(true),
					s.MinWidth(0),
					s.Shrink(1),
				)
			}
			ui.Spacer()
			if hasFile && actions != nil {
				codeHeaderAction(t, icons.ExternalLink, "Open", "Open file "+filePath, func() {
					actions.OpenFile(filePath, fileLine)
				})
			}
			if isRunnableCodeLanguage(b.Language) && actions != nil {
				codeHeaderAction(t, icons.Terminal, "Run", "Run code in terminal", func() {
					actions.RunInTerminal(ui.Untrack(b.Code), b.Language)
				})
			}
			codeHeaderCopyAction(t, copied, func() {
				text := ui.Untrack(b.Code)
				if c != nil {
					c.WriteClipboard(text)
				}
				copied.Set(true)
				if onCopyFeedback != nil {
					onCopyFeedback("Copied code block")
				}
				if cancel != nil {
					cancel()
				}
				if c != nil {
					cancel = c.After(2*time.Second, func() { copied.Set(false) })
				}
			})
		})
		b.Body()
	})
}

func ghostActionButton(t kit.Tokens, label string, onClick func(), content func(), extra ...s.Attr) ui.Element {
	p := t.Palette
	attrs := make([]s.Attr, 0, 12+len(extra))
	attrs = append(attrs,
		s.Align(s.Center),
		s.NoShrink(true),
		s.Height(kit.IconButtonCompact),
		s.Gap(5),
		s.Padding(0, 8),
		s.Radius(kit.RadiusSM),
		s.BorderWidth(1),
		s.BorderColor(s.Transparent),
		s.Cursor(s.CursorPointer),
		s.TextColor(kit.Color(p.TextSub)),
		s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.08)), s.TextColor(kit.Color(p.TextMain))),
		kit.FocusRing(t),
	)
	btn := ui.Row().Role(ui.RoleButton).Label(label).Focusable().Style(append(attrs, extra...)...)
	btn.OnClick(onClick)
	btn.Children(content)
	return btn
}

func codeHeaderAction(t kit.Tokens, iconName, text, label string, onClick func()) {
	var extra []s.Attr
	if text == "" {
		extra = []s.Attr{s.Size(kit.IconButtonCompact), s.Justify(s.Center), s.Padding(0)}
	}
	ghostActionButton(t, label, onClick, func() {
		icons.Render(iconName, kit.IconSizeMicro)
		if text != "" {
			ui.Text(text).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.NoWrap(true),
			)
		}
	}, extra...)
}

func lightboxHeaderAction(t kit.Tokens, iconName, text, label string, onClick func()) {
	ghostActionButton(t, label, onClick, func() {
		icons.Render(iconName, kit.IconSizeControl)
		if text != "" {
			ui.Text(text).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.NoWrap(true),
			)
		}
	}, s.Height(kit.IconButtonStandard))
}

func codeHeaderCopyAction(t kit.Tokens, copied *ui.Signal[bool], onClick func()) {
	ghostActionButton(t, "Copy code", onClick, func() {
		ui.Show(copied, func() {
			icons.Render(icons.Check, kit.IconSizeMicro)
		}, func() {
			icons.Render(icons.Copy, kit.IconSizeMicro)
		})
		ui.Text(func() string {
			if copied.Get() {
				return "Copied"
			}
			return "Copy"
		}).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.NoWrap(true),
		)
	})
}

// BodySegmentKind distinguishes plain Markdown from embedded OpenUI Lang blocks.
type BodySegmentKind uint8

const (
	BodySegmentMarkdown BodySegmentKind = iota
	BodySegmentOpenUI
)

type BodySegment struct {
	Kind BodySegmentKind
	Text string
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

// SplitOpenUISegments splits raw assistant text around fenced ```openui blocks
// (skipping ```openui-js) so Markdown and native OpenUI views render inline.
func SplitOpenUISegments(raw string) []BodySegment {
	if !strings.Contains(raw, "```") {
		if raw == "" {
			return nil
		}
		return []BodySegment{{Kind: BodySegmentMarkdown, Text: raw}}
	}
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	var segs []BodySegment
	var mdBuf []string
	var ouiBuf []string
	inOpenUI := false
	inOtherFence := false
	openTicks := 0
	otherTicks := 0
	var quote byte

	flush := func(buf *[]string, kind BodySegmentKind) {
		if len(*buf) == 0 {
			return
		}
		joined := strings.TrimSpace(strings.Join(*buf, "\n"))
		*buf = (*buf)[:0]
		if joined != "" {
			segs = append(segs, BodySegment{Kind: kind, Text: joined})
		}
	}

	for _, ln := range lines {
		if inOpenUI {
			if quote == 0 {
				if ticks, rest, ok := parseBacktickFence(ln); ok && ticks >= openTicks && strings.TrimSpace(rest) == "" {
					inOpenUI = false
					openTicks = 0
					flush(&ouiBuf, BodySegmentOpenUI)
					continue
				}
			}
			ouiBuf = append(ouiBuf, ln)
			quote = advanceOpenUIQuote(ln, quote)
			continue
		}
		if inOtherFence {
			mdBuf = append(mdBuf, ln)
			if ticks, rest, ok := parseBacktickFence(ln); ok && ticks >= otherTicks && strings.TrimSpace(rest) == "" {
				inOtherFence = false
				otherTicks = 0
			}
			continue
		}
		if ticks, rest, ok := parseBacktickFence(ln); ok {
			restTrim := strings.TrimSpace(rest)
			tag := restTrim
			inlineCode := ""
			if sp := strings.IndexAny(restTrim, " \t"); sp >= 0 {
				tag = restTrim[:sp]
				inlineCode = strings.TrimSpace(restTrim[sp+1:])
			}
			if strings.ToLower(tag) == "openui" {
				flush(&mdBuf, BodySegmentMarkdown)
				inOpenUI = true
				openTicks = ticks
				quote = 0
				if inlineCode != "" {
					ouiBuf = append(ouiBuf, inlineCode)
					quote = advanceOpenUIQuote(inlineCode, 0)
				}
				continue
			}
			inOtherFence = true
			otherTicks = ticks
			mdBuf = append(mdBuf, ln)
			continue
		}
		mdBuf = append(mdBuf, ln)
	}
	if inOpenUI {
		flush(&ouiBuf, BodySegmentOpenUI)
	}
	flush(&mdBuf, BodySegmentMarkdown)
	return segs
}

func containsOpenUIFence(raw string) bool {
	if !strings.Contains(raw, "```") {
		return false
	}
	for _, seg := range SplitOpenUISegments(raw) {
		if seg.Kind == BodySegmentOpenUI {
			return true
		}
	}
	return false
}

// RenderMarkdownBody renders actively streaming rows with markdown.Stream and
// all finished history rows with static markdown.View + oversize downgrade.
func RenderMarkdownBody(t kit.Tokens, opts *markdown.Options, row *MessageRow) {
	RenderMessageContent(t, opts, nil, row)
}

func renderOpenUIDoc(
	t kit.Tokens,
	doc *openui.Document,
	row *MessageRow,
	slot int,
	onAction func(openui.ActionEvent),
) {
	if doc == nil || doc.Root == nil {
		return
	}
	openui.RenderDocument(openui.RenderProps{
		Tokens:   t,
		Doc:      doc,
		Runtime:  row.openuiRuntime(slot),
		OnAction: onAction,
	})
}

var chatOpenUILib = sync.OnceValue(openui.DefaultNeoWarpLibrary)

func renderMessageSegments(
	t kit.Tokens,
	opts *markdown.Options,
	row *MessageRow,
	raw string,
	streaming bool,
	onOpenUI func(openui.ActionEvent),
) {
	if raw == "" {
		return
	}
	lib := chatOpenUILib()
	ouiIdx := 0
	for _, bseg := range SplitOpenUISegments(raw) {
		if bseg.Kind == BodySegmentOpenUI {
			slot := ouiIdx
			ouiIdx++
			var doc *openui.Document
			if streaming {
				doc = openui.NewStreamParser(lib).WriteChunk(bseg.Text)
			} else {
				doc = openui.ParseBatch(lib, bseg.Text)
			}
			renderOpenUIDoc(t, doc, row, slot, onOpenUI)
			continue
		}
		if streaming {
			markdown.View(bseg.Text, opts).Style(s.Width(s.Fill))
			continue
		}
		for _, seg := range declarative.DowngradeOversizeMarkdown(bseg.Text, DefaultOversizeParagraphBytes) {
			if seg.Kind == declarative.SegmentPlainDowngraded {
				renderDowngradedBlock(t, seg)
			} else {
				markdown.View(seg.Text, opts).Style(s.Width(s.Fill))
			}
		}
	}
}

// RenderMessageContent renders a message row's Markdown text together with any
// embedded ```openui blocks or structured OpenUISource natively via openui.
func RenderMessageContent(t kit.Tokens, opts *markdown.Options, actions ChatActions, row *MessageRow) {
	renderMessageContentScaled(t, nil, opts, actions, row)
}

func renderMessageContentScaled(
	t kit.Tokens,
	scaleSig *ui.Signal[int],
	opts *markdown.Options,
	actions ChatActions,
	row *MessageRow,
) {
	if row == nil {
		return
	}
	resolveScaled := func() kit.Tokens {
		if scaleSig == nil {
			return t
		}
		return scaledChatTokens(t, scaleSig.Get())
	}
	onOpenUI := func(ev openui.ActionEvent) {
		if actions != nil {
			actions.OpenUIAction(row.ID, ev)
		}
	}
	hasStreamingOpenUI := ui.NewMemo(func() bool {
		return row.Streaming.Get() && containsOpenUIFence(row.Text.Get())
	})
	ui.Show(row.Streaming, func() {
		ui.Show(hasStreamingOpenUI, func() {
			ui.Dynamic(func() {
				renderMessageSegments(resolveScaled(), opts, row, row.Text.Get(), true, onOpenUI)
			})
		}, func() {
			markdown.Stream(row.Text, row.Done, opts).Style(s.Width(s.Fill))
		})
	}, func() {
		ui.Dynamic(func() {
			renderMessageSegments(resolveScaled(), opts, row, row.Text.Get(), false, onOpenUI)
		})
	})

	if row.OpenUISource != nil {
		ui.Dynamic(func() {
			st := resolveScaled()
			src := strings.TrimSpace(row.OpenUISource.Get())
			if src == "" {
				return
			}
			renderOpenUIDoc(st, openui.ParseBatch(chatOpenUILib(), src), row, -1, onOpenUI)
		})
	}
}

func renderDowngradedBlock(t kit.Tokens, seg declarative.MarkdownSegment) {
	p := t.Palette
	ui.Column().Style(
		chatSurfaceAttrs(
			t,
			kit.Color(p.Surface1),
			kit.Color(p.StatusWarning).Alpha(0.55),
			kit.RadiusMD,
			s.Width(s.Fill),
			s.Padding(8, 10),
			s.Gap(6),
		)...,
	).Children(func() {
		kit.Badge(kit.BadgeProps{
			Tokens: t,
			Text:   "Plain text fallback",
			Tone:   kit.BadgeWarning,
		})
		ui.Text(seg.Text).Style(
			kit.ApplyTerminalFont(t.TerminalFont),
			s.TextColor(kit.Color(p.TextMain)),
			s.Width(s.Fill),
		)
	})
}
