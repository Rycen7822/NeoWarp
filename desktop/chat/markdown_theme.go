package chat

import (
	"strconv"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/preview"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
	"github.com/egoist/mygo/ui/syntax"
)

type importantInkCacheKey struct {
	isLight bool
	canvas  theme.RGBA
}

type codeColorsCacheKey struct {
	isLight    bool
	bg         theme.RGBA
	bodyInk    s.Color
	linkInk    s.Color
	successInk s.Color
	errorInk   s.Color
}

var (
	chatColorCacheMu    sync.RWMutex
	importantInkCache   = make(map[importantInkCacheKey]s.Color, 8)
	chatCodeColorsCache = make(map[codeColorsCacheKey]markdown.CodeColors, 8)
)

func cachedImportantInk(isLight bool, canvas theme.RGBA) s.Color {
	key := importantInkCacheKey{isLight: isLight, canvas: canvas}
	chatColorCacheMu.RLock()
	col, ok := importantInkCache[key]
	chatColorCacheMu.RUnlock()
	if ok {
		return col
	}
	importantRGBA := theme.RGBA{R: 0xAB, G: 0x7D, B: 0xF8, A: 255}
	if isLight {
		importantRGBA = theme.RGBA{R: 0x82, G: 0x50, B: 0xDF, A: 255}
	}
	col = kit.Color(
		theme.ForegroundColorWithMinimumContrast(importantRGBA, canvas, theme.MinContrastText),
	)
	chatColorCacheMu.Lock()
	if len(importantInkCache) >= 64 {
		clear(importantInkCache)
	}
	importantInkCache[key] = col
	chatColorCacheMu.Unlock()
	return col
}

func buildChatMarkdownTheme(ct chatTokens, plain bool) *markdown.Theme {
	importantInk := cachedImportantInk(ct.IsLight, ct.CanvasRGBA)
	mt := &markdown.Theme{
		FontSize:            ct.BodySize,
		Font:                ct.UIFontFamily,
		CodeFont:            ct.MonoFontFamily,
		LineHeight:          1.5,
		BlockSpacing:        0.77,
		ItemSpacing:         0.23,
		ListIndent:          1.5,
		CodeSize:            0.9,
		InlineCodeSize:      0.9,
		CodeLineHeight:      1.38,
		StrongWeight:        s.Semibold,
		QuoteBarWidth:       2,
		QuoteBar:            ct.HairlineStrong,
		Rule:                ct.HairlineSubtle,
		TableBorder:         ct.HairlineSubtle,
		TableHeader:         ct.CodeBG,
		TableStripe:         s.Color{},
		TableCellPadding:    [2]float32{0.6, 0.4},
		TableMaxColumn:      16,
		CodeBlockBackground: ct.CodeBG,
		CodeBlockBorder:     ct.HairlineSubtle,
		CodeBlockRadius:     ChatRadiusMD,
		CodeBlockPadding:    0.85,
		Mark:                ct.FindMatchBG,
		Checkbox:            ct.PrimaryFill,
		Alerts: [5]markdown.Color{
			ct.LinkInk,
			ct.SuccessInk,
			importantInk,
			ct.WarnInk,
			ct.ErrorInk,
		},
	}

	headingSizes := [6]float32{1.2857, 1.1429, 1.0714, 1.0, 1.0, 1.0}
	headingColor := ct.StrongInk
	if plain {
		mt.Text = ct.MutedInk
		mt.Strong = ct.MutedInk
		mt.Muted = ct.HintInk
		mt.QuoteText = ct.HintInk
		mt.Link = ct.MutedInk
		mt.Code = ct.MutedInk
		mt.CodeBackground = ct.SubtleFill
		mt.CodeColors = buildPlainCodeColors(ct)
		headingColor = ct.MutedInk
	} else {
		mt.Text = ct.BodyInk
		mt.Strong = ct.StrongInk
		mt.Muted = ct.MutedInk
		mt.QuoteText = ct.MutedInk
		mt.Link = ct.LinkInk
		mt.Code = ct.BodyInk
		mt.CodeBackground = ct.InlineCodeBG
		mt.CodeColors = buildChatCodeColorsFromTokens(ct)
	}
	for i, sz := range headingSizes {
		mt.Headings[i] = markdown.HeadingStyle{
			Size:   sz,
			Weight: s.Semibold,
			Color:  headingColor,
			Top:    1.54,
			Bottom: 0.77,
		}
	}
	return mt
}

func BuildChatPlainMarkdownOptions(tokens kit.Tokens, scale int) *markdown.Options {
	ct := resolveChatTokens(tokens, scale)
	mt := buildChatMarkdownTheme(ct, true)
	opts := &markdown.Options{
		Theme:              mt,
		Extensions:         parser.Default | parser.ExtDollarMath,
		PreserveLineBreaks: true,
	}
	registerChatMarkdownMeta(opts, ct.FontScale)
	opts.CodeBlock = func(b *markdown.CodeBlockView) {
		renderChatCodeBlock(ct.Tokens, opts, b, nil, true)
	}
	opts.Math = func(tex string) {
		renderChatMathBlock(ct.Tokens, opts, tex, true)
	}
	opts.InlineMath = func(tex string, size float32) (markdown.InlineObject, bool) {
		return renderChatInlineMath(ct.Tokens, opts, tex, size, true)
	}
	return opts
}

func BuildChatMarkdownOptions(
	tokens kit.Tokens,
	fontScale int,
	actions ChatActions,
	_ func(string),
) (*markdown.Options, *ImageLRU) {
	return buildChatMarkdownOptionsWithLoader(tokens, fontScale, actions, nil, nil)
}

func chatMarkdownCodeLink(code string) (string, bool) {
	p, ln, ok := DetectInlineCodePath(code)
	if !ok {
		return "", false
	}
	if ln > 0 {
		return "neowarp-file:" + p + ":" + strconv.Itoa(ln), true
	}
	return "neowarp-file:" + p, true
}

func openChatFileFromClick(actions ChatActions, path string, line int) {
	if actions == nil || strings.TrimSpace(path) == "" {
		return
	}
	if c := ui.Current(); c != nil && preview.IsExternalClickModifier(c.Modifiers(), "") {
		actions.OpenFileExternal(path)
		return
	}
	actions.OpenFile(path, line)
}

// HandleMarkdownLink opens file links in Preview on plain click or via the OS default app on Ctrl/Cmd+Click.
func HandleMarkdownLink(actions ChatActions, dest string) {
	trimmed := strings.TrimSpace(dest)
	const swarmPrefix = "sidecar://swarm/"
	if len(trimmed) >= len(swarmPrefix) && strings.EqualFold(trimmed[:len(swarmPrefix)], swarmPrefix) {
		if actions != nil {
			actions.OpenSwarmPanel()
		}
		return
	}
	if strings.HasPrefix(trimmed, "neowarp-file:") {
		rest := strings.TrimPrefix(trimmed, "neowarp-file:")
		if preview.ValidatePathSafety(rest) != nil {
			return
		}
		p, ln, ok := DetectInlineCodePath(rest)
		if !ok {
			p, ln, ok = preview.ParseMarkdownFileLink(rest)
		}
		if ok {
			p = preview.NormalizeFilePath(p)
			if p != "" && preview.ValidatePathSafety(p) == nil {
				openChatFileFromClick(actions, p, ln)
			}
		}
		return
	}
	if p, ln, ok := preview.ParseMarkdownFileLink(trimmed); ok {
		openChatFileFromClick(actions, p, ln)
		return
	}
	if !ui.SafeToOpen(dest) {
		return
	}
	if c := ui.Current(); c != nil {
		c.OpenURL(dest)
	}
}

func chatMarkdownOnLink(actions ChatActions) func(string) {
	return func(dest string) {
		HandleMarkdownLink(actions, dest)
	}
}

func buildChatMarkdownOptionsWithLoader(
	tokens kit.Tokens,
	fontScale int,
	actions ChatActions,
	cache *ImageLRU,
	loadImage func(url string) (ui.ImageSource, error),
) (*markdown.Options, *ImageLRU) {
	ct := resolveChatTokens(tokens, fontScale)
	t := ct.Tokens
	mt := buildChatMarkdownTheme(ct, false)

	opts := &markdown.Options{
		Theme:              mt,
		Extensions:         parser.Default | parser.ExtDollarMath,
		PreserveLineBreaks: true,
		CodeLink:           chatMarkdownCodeLink,
		OnLink:             chatMarkdownOnLink(actions),
	}
	registerChatMarkdownMeta(opts, ct.FontScale)

	if cache == nil {
		cache = NewImageLRU(opts, DefaultImageLRUCapacity)
	} else {
		cache.BindOptions(opts)
	}
	bindMarkdownImageLoader(opts, cache, loadImage)
	if loadImage != nil {
		opts.LoadImage = cache.WrapLoadImage(loadImage)
	}
	opts.CodeBlock = func(b *markdown.CodeBlockView) {
		renderChatCodeBlock(t, opts, b, actions, false)
	}
	opts.Code = buildChatCodeFenceHandlers(t, opts, actions)
	opts.Math = func(tex string) {
		renderChatMathBlock(t, opts, tex, false)
	}
	opts.InlineMath = func(tex string, size float32) (markdown.InlineObject, bool) {
		return renderChatInlineMath(t, opts, tex, size, false)
	}
	opts.OnTask = buildChatTaskHandler(opts, actions)
	opts.Block = buildChatBlockHandler(t, opts, actions, cache, loadImage)
	opts.Preview = func(dest string) func(tip ui.Element) {
		return buildMarkdownLinkPreview(t, opts, cache, dest)
	}
	return opts, cache
}

func buildPlainCodeColors(ct chatTokens) *markdown.CodeColors {
	cc := &markdown.CodeColors{Text: ct.MutedInk}
	cc.Tokens[syntax.TokenComment].Italic = true
	cc.Tokens[syntax.TokenHeading].Bold = true
	cc.Tokens[syntax.TokenStrong].Bold = true
	cc.Tokens[syntax.TokenEmphasis].Italic = true
	return cc
}

func buildChatCodeColors(p theme.DerivedPalette) *markdown.CodeColors {
	ct := resolveChatTokens(kit.Tokens{Palette: p}, DefaultFontScale)
	return buildChatCodeColorsFromTokens(ct)
}

func buildChatCodeColorsFromTokens(ct chatTokens) *markdown.CodeColors {
	p := ct.Tokens.Palette
	bg := chatRGBA(ct.CodeBG.R, ct.CodeBG.G, ct.CodeBG.B)
	if ct.IsLight && p.Surface1.A > 0 {
		bg = p.Surface1.Solid()
	}
	key := codeColorsCacheKey{
		isLight:    ct.IsLight,
		bg:         bg,
		bodyInk:    ct.BodyInk,
		linkInk:    ct.LinkInk,
		successInk: ct.SuccessInk,
		errorInk:   ct.ErrorInk,
	}
	chatColorCacheMu.RLock()
	cached, ok := chatCodeColorsCache[key]
	chatColorCacheMu.RUnlock()
	if ok {
		cp := cached
		return &cp
	}

	legible := func(r, g, b uint8) s.Color {
		c := theme.RGBA{R: r, G: g, B: b, A: 255}
		return kit.Color(theme.ForegroundColorWithMinimumContrast(c, bg, theme.MinContrastText))
	}
	cc := markdown.CodeColors{
		Text: ct.BodyInk,
	}
	if ct.IsLight {
		cc.Tokens[syntax.TokenKeyword].Color = legible(0xAF, 0x00, 0xDB)
		cc.Tokens[syntax.TokenOperator].Color = legible(0x38, 0x3A, 0x42)
		cc.Tokens[syntax.TokenType].Color = legible(0x26, 0x7F, 0x99)
		cc.Tokens[syntax.TokenFunction].Color = legible(0x79, 0x5E, 0x26)
		cc.Tokens[syntax.TokenMeta].Color = legible(0xAF, 0x00, 0xDB)
		cc.Tokens[syntax.TokenProperty].Color = legible(0x00, 0x10, 0x80)
		cc.Tokens[syntax.TokenConstant].Color = legible(0x00, 0x70, 0xC1)
		cc.Tokens[syntax.TokenNumber].Color = legible(0x09, 0x86, 0x58)
		cc.Tokens[syntax.TokenAttribute].Color = legible(0x00, 0x70, 0xC1)
		cc.Tokens[syntax.TokenString].Color = legible(0xA3, 0x15, 0x15)
		cc.Tokens[syntax.TokenEscape].Color = legible(0xB5, 0x47, 0x08)
		cc.Tokens[syntax.TokenRegexp].Color = legible(0x81, 0x1F, 0x3F)
		cc.Tokens[syntax.TokenTag].Color = legible(0x80, 0x00, 0x00)
		cc.Tokens[syntax.TokenComment].Color = legible(0x6A, 0x73, 0x7D)
		cc.Tokens[syntax.TokenCode].Color = legible(0x09, 0x86, 0x58)
		cc.Tokens[syntax.TokenHeading].Color = legible(0x09, 0x4D, 0x9C)
		cc.Tokens[syntax.TokenLink].Color = legible(0x09, 0x4D, 0x9C)
	} else {
		cc.Tokens[syntax.TokenKeyword].Color = legible(0xC5, 0x86, 0xC0)
		cc.Tokens[syntax.TokenOperator].Color = legible(0xD4, 0xD4, 0xD4)
		cc.Tokens[syntax.TokenType].Color = legible(0x4E, 0xC9, 0xB0)
		cc.Tokens[syntax.TokenFunction].Color = legible(0xDC, 0xDC, 0xAA)
		cc.Tokens[syntax.TokenMeta].Color = legible(0xC5, 0x86, 0xC0)
		cc.Tokens[syntax.TokenProperty].Color = legible(0x9C, 0xDC, 0xFE)
		cc.Tokens[syntax.TokenConstant].Color = legible(0x4F, 0xC1, 0xFF)
		cc.Tokens[syntax.TokenNumber].Color = legible(0xB5, 0xCE, 0xA8)
		cc.Tokens[syntax.TokenAttribute].Color = legible(0x9C, 0xDC, 0xFE)
		cc.Tokens[syntax.TokenString].Color = legible(0xCE, 0x91, 0x78)
		cc.Tokens[syntax.TokenEscape].Color = legible(0xD7, 0xBA, 0x7D)
		cc.Tokens[syntax.TokenRegexp].Color = legible(0xD1, 0x69, 0x69)
		cc.Tokens[syntax.TokenTag].Color = legible(0x56, 0x9C, 0xD6)
		cc.Tokens[syntax.TokenComment].Color = legible(0x8A, 0x91, 0x99)
		cc.Tokens[syntax.TokenCode].Color = legible(0xCE, 0x91, 0x78)
		cc.Tokens[syntax.TokenHeading].Color = ct.LinkInk
		cc.Tokens[syntax.TokenLink].Color = ct.LinkInk
	}
	cc.Tokens[syntax.TokenComment].Italic = true
	cc.Tokens[syntax.TokenHeading].Bold = true
	cc.Tokens[syntax.TokenInserted].Color = ct.SuccessInk
	cc.Tokens[syntax.TokenDeleted].Color = ct.ErrorInk
	cc.Tokens[syntax.TokenInvalid].Color = ct.ErrorInk
	cc.Tokens[syntax.TokenStrong].Bold = true
	cc.Tokens[syntax.TokenEmphasis].Italic = true

	chatColorCacheMu.Lock()
	if len(chatCodeColorsCache) >= 64 {
		clear(chatCodeColorsCache)
	}
	chatCodeColorsCache[key] = cc
	chatColorCacheMu.Unlock()
	cp := cc
	return &cp
}
