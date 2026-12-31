package declarative

import (
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/desktop/declarative/mathview"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"
	mdparser "github.com/egoist/mygo/ui/markdown/parser"
	"github.com/egoist/mygo/ui/syntax"
)

const (
	diffMaxBodyHeightPX     float32 = 1000
	FlatDiffSeparatorHeight float32 = 24
)

type diffEditorThemeCacheKey struct {
	palette theme.DerivedPalette
	ruler   theme.LayoutRuler
	uiFam   string
	uiSize  float32
}

type markdownThemeCacheKey struct {
	palette theme.DerivedPalette
	uiFam   string
	uiSize  float32
	termFam string
	termLH  float32
}

var (
	declThemeCacheMu     sync.RWMutex
	diffEditorThemeCache = make(map[diffEditorThemeCacheKey]editor.Theme, 8)
	markdownThemeCache   = make(map[markdownThemeCacheKey]markdown.Theme, 8)
)

func BuildMarkdownTheme(tokens kit.Tokens) *markdown.Theme {
	t := kit.ResolveTokens(tokens)
	p := t.Palette
	uiFont := kit.NormalizeUIFont(t.UIFont)
	termFont := kit.NormalizeTerminalFont(t.TerminalFont)

	key := markdownThemeCacheKey{
		palette: p,
		uiFam:   uiFont.Family,
		uiSize:  uiFont.Size,
		termFam: termFont.Family,
		termLH:  termFont.LineHeight,
	}
	declThemeCacheMu.RLock()
	if cached, ok := markdownThemeCache[key]; ok {
		declThemeCacheMu.RUnlock()
		cp := cached
		if cached.CodeColors != nil {
			ccCopy := *cached.CodeColors
			cp.CodeColors = &ccCopy
		}
		return &cp
	}
	declThemeCacheMu.RUnlock()

	codeBg := p.Surface1
	codeCol := func(c theme.RGBA) s.Color {
		return kit.Color(theme.ForegroundColorWithMinimumContrast(c.Solid(), codeBg, theme.MinContrastText))
	}
	accentCol := kit.AccentFill(p)

	cc := &markdown.CodeColors{
		Text: kit.Color(p.TextMain),
	}
	cc.Tokens[syntax.TokenKeyword].Color = codeCol(p.Raw.ANSI.Normal.Magenta)
	cc.Tokens[syntax.TokenOperator].Color = codeCol(p.Raw.ANSI.Normal.Cyan)
	cc.Tokens[syntax.TokenType].Color = codeCol(p.Raw.ANSI.Normal.Yellow)
	cc.Tokens[syntax.TokenFunction].Color = codeCol(p.Raw.ANSI.Normal.Blue)
	cc.Tokens[syntax.TokenMeta].Color = codeCol(p.Raw.ANSI.Bright.Magenta)
	cc.Tokens[syntax.TokenProperty].Color = codeCol(p.Raw.ANSI.Bright.Cyan)
	cc.Tokens[syntax.TokenConstant].Color = codeCol(p.Raw.ANSI.Bright.Blue)
	cc.Tokens[syntax.TokenNumber].Color = codeCol(p.Raw.ANSI.Bright.Yellow)
	cc.Tokens[syntax.TokenAttribute].Color = codeCol(p.Raw.ANSI.Normal.Cyan)
	cc.Tokens[syntax.TokenString].Color = codeCol(p.Raw.ANSI.Normal.Green)
	cc.Tokens[syntax.TokenEscape].Color = codeCol(p.Raw.ANSI.Bright.Yellow)
	cc.Tokens[syntax.TokenRegexp].Color = codeCol(p.Raw.ANSI.Bright.Green)
	cc.Tokens[syntax.TokenTag].Color = codeCol(p.Raw.ANSI.Normal.Red)
	cc.Tokens[syntax.TokenComment].Color = kit.Color(p.TextSub)
	cc.Tokens[syntax.TokenHeading].Color = accentCol
	cc.Tokens[syntax.TokenHeading].Bold = true
	cc.Tokens[syntax.TokenLink].Color = accentCol
	cc.Tokens[syntax.TokenCode].Color = codeCol(p.Raw.ANSI.Normal.Green)
	cc.Tokens[syntax.TokenInserted].Color = codeCol(p.Raw.ANSI.Normal.Green)
	cc.Tokens[syntax.TokenDeleted].Color = codeCol(p.Raw.ANSI.Normal.Red)
	cc.Tokens[syntax.TokenInvalid].Color = codeCol(p.StatusError)
	cc.Tokens[syntax.TokenStrong].Bold = true
	cc.Tokens[syntax.TokenEmphasis].Italic = true

	mt := &markdown.Theme{
		FontSize:       uiFont.Size,
		Font:           uiFont.Family,
		CodeFont:       termFont.Family,
		LineHeight:     1.5,
		CodeLineHeight: termFont.LineHeight,
		Text:           kit.Color(p.TextMain),
		Muted:          kit.Color(p.TextSub),
		Link:           accentCol,
		Strong:         kit.Color(p.TextMain),
		StrongWeight:   s.Semibold,
		Code:           kit.Color(p.TextMain),
		CodeBackground: kit.Color(p.Surface2),
		CodeSize:       0.9,
		BlockSpacing:   0.75,
		ItemSpacing:    0.25,
		ListIndent:     1.5,
		QuoteBar:       kit.Color(p.Outline),
		QuoteText:      kit.Color(p.TextSub),
		QuoteBarWidth:  3,
		Alerts: [5]markdown.Color{
			accentCol,
			kit.Color(p.StatusGreen),
			codeCol(p.Raw.ANSI.Normal.Magenta),
			kit.Color(p.StatusWarning),
			kit.Color(p.StatusError),
		},
		Rule:                kit.Color(p.Outline),
		CodeBlockBackground: kit.Color(p.Surface1),
		CodeBlockBorder:     kit.Color(p.Outline),
		CodeBlockRadius:     kit.RadiusMD,
		CodeBlockPadding:    0.75,
		CodeColors:          cc,
		TableBorder:         kit.Color(p.Outline),
		TableHeader:         kit.Color(p.Surface2),
		TableStripe:         kit.Color(p.Surface1),
		TableCellPadding:    [2]float32{0.6, 0.4},
		TableMaxColumn:      24,
		Mark:                kit.Color(p.AccentOverlay),
		Checkbox:            accentCol,
	}
	declThemeCacheMu.Lock()
	if len(markdownThemeCache) >= 16 {
		clear(markdownThemeCache)
	}
	stored := *mt
	ccStored := *cc
	stored.CodeColors = &ccStored
	markdownThemeCache[key] = stored
	declThemeCacheMu.Unlock()
	return mt
}

func renderMarkdownView(rc RenderContext) ui.Element {
	t := kit.ResolveTokens(rc.Tokens)
	spec, ok := rc.Spec.(viewsv1.MarkdownSpec)
	if !ok {
		return renderMissingNotice(rc.Tokens, t.T(i18n.KeyDeclarativeInvalidMarkdownViewPayload))
	}

	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius) * 2
	opts := &markdown.Options{
		Theme:              BuildMarkdownTheme(t),
		Extensions:         mdparser.Default | mdparser.ExtDollarMath,
		PreserveLineBreaks: true,
		InlineMath: func(tex string, size float32) (markdown.InlineObject, bool) {
			return mathview.InlineObject(tex, size, kit.Color(p.TextMain), t)
		},
		Math: func(tex string) {
			mathview.BlockView(mathview.BlockProps{
				Tokens:      t,
				TeX:         tex,
				CopyLabel:   t.T(i18n.KeyChatCopyTex),
				SourceLabel: t.T(i18n.KeyChatMathSource),
				RenderLabel: t.T(i18n.KeyChatMathRender),
			})
		},
	}
	if rc.Controller != nil {
		opts.OnLink = rc.Controller.markdownLinkHandler()
	}

	root := ui.Column().Label("Declarative Markdown View").Style(
		s.Width(s.Fill),
		s.Padding(pad),
		s.Gap(float32(r.PanelRadius)),
		s.Background(kit.Color(p.Raw.Background)),
	)

	var streamBuf *MarkdownStreamBuffer
	if rc.Controller != nil {
		streamBuf = rc.Controller.StreamBuffer()
	}

	root.Children(func() {
		if spec.Content != "" {
			segs := DowngradeOversizeMarkdown(spec.Content, spec.MaxParagraphBytes)
			for i, seg := range segs {
				if seg.Kind == SegmentPlainDowngraded {
					renderDowngradedPlainSegment(t, seg, i)
				} else {
					markdown.View(seg.Text, opts).Style(s.Width(s.Fill))
				}
			}
		}

		if streamBuf != nil {
			markdown.Stream(streamBuf.MarkdownSignal(), streamBuf.DoneSignal(), opts).Style(
				s.Width(s.Fill),
			)
			ui.Dynamic(func() {
				if sig := streamBuf.DowngradeVersionSignal(); sig != nil {
					if sig.Get() == 0 {
						return
					}
				} else {
					_ = streamBuf.VersionSignal().Get()
				}
				segs := streamBuf.Segments()
				for i, seg := range segs {
					if seg.Kind == SegmentPlainDowngraded {
						renderDowngradedPlainSegment(t, seg, i)
					}
				}
			})
		}

		if spec.Content == "" && streamBuf == nil {
			ui.Text(t.T(i18n.KeyDeclarativeEmptyMarkdownDocument)).Style(
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextSub)),
			)
		}
	})

	return root
}

func renderDowngradedPlainSegment(t kit.Tokens, seg MarkdownSegment, idx int) {
	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius)

	card := ui.Column().Label(fmt.Sprintf("Downgraded plain text chunk %d", idx)).Style(
		s.Width(s.Fill),
		s.Padding(10, 12),
		s.Gap(float32(r.ControlRadius)),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(p.StatusWarning).Alpha(0.55)),
		s.Radius(kit.RadiusMD),
	)
	card.Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(pad),
		).Children(func() {
			kit.Badge(kit.BadgeProps{
				Tokens: t,
				Text:   t.T(i18n.KeyDeclarativePlainTextFallback),
				Tone:   kit.BadgeWarning,
			})
			reason := seg.DowngradedReason
			if reason == "" {
				reason = t.T(i18n.KeyDeclarativeOversizeBlockDowngradedFor60hz)
			}
			ui.Text(reason).Style(
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextSub)),
				s.SingleLine(true),
				s.Grow(1),
				s.MinWidth(0),
			)
		})

		ui.Text(seg.Text).Style(
			kit.ApplyTerminalFont(t.TerminalFont),
			s.TextColor(kit.Color(p.TextMain)),
			s.Width(s.Fill),
		)
	})
}

func BuildDiffEditorTheme(tokens kit.Tokens) *editor.Theme {
	t := kit.ResolveTokens(tokens)
	key := diffEditorThemeCacheKey{
		palette: t.Palette,
		ruler:   t.Ruler,
		uiFam:   t.UIFont.Family,
		uiSize:  t.UIFont.Size,
	}
	declThemeCacheMu.RLock()
	if cached, ok := diffEditorThemeCache[key]; ok {
		declThemeCacheMu.RUnlock()
		cp := cached
		return &cp
	}
	declThemeCacheMu.RUnlock()

	dp := kit.ResolveDiffPalette(t)

	uiTheme := theme.ToUIThemeWithRuler(t.Palette, t.Ruler)
	kit.ApplyUIFontTheme(uiTheme, t.UIFont)

	et := theme.ToDiffEditorTheme(t.Palette, uiTheme)
	et.Added = kit.Color(dp.AddedInline)
	et.Deleted = kit.Color(dp.RemovedInline)

	declThemeCacheMu.Lock()
	if len(diffEditorThemeCache) >= 16 {
		clear(diffEditorThemeCache)
	}
	diffEditorThemeCache[key] = *et
	declThemeCacheMu.Unlock()
	return et
}

func renderDiffView(rc RenderContext) ui.Element {
	t := kit.ResolveTokens(rc.Tokens)
	spec, ok := rc.Spec.(viewsv1.DiffSpec)
	if !ok {
		return renderMissingNotice(rc.Tokens, t.T(i18n.KeyDeclarativeInvalidDiffViewPayload))
	}

	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius)

	var ds *editor.DiffState
	if rc.Controller != nil {
		ds = rc.Controller.diffStateRef()
	}
	if ds == nil && strings.TrimSpace(spec.UnifiedDiff) != "" {
		ds = buildDeclarativeDiffState(spec, t)
	}

	root := ui.Column().Label("Declarative Diff View").Style(
		s.Width(s.Fill),
		s.Padding(pad),
		s.Gap(pad),
		s.Background(kit.ChatCanvas(p)),
	)

	root.Children(func() {
		card := ui.Column().Style(
			s.Width(s.Fill),
			s.Background(kit.ChatCanvas(p)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
			s.Radius(kit.RadiusMD),
			s.Overflow(s.Clip),
		)
		card.Children(func() {
			ui.Row().Role(ui.RoleBanner).Label("Diff file header").Style(
				s.Width(s.Fill),
				s.MinHeight(36),
				s.NoShrink(true),
				s.Align(s.Center),
				s.Gap(pad),
				s.Padding(4, 12),
				s.Background(kit.ChatSurface(p)),
				s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				ui.Text(kit.ElidePathStart(spec.Path, 52)).TruncateStart().Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.FontWeight(s.Medium),
					s.TextColor(kit.Color(p.TextMain)),
					s.SingleLine(true),
					s.Grow(1),
					s.MinWidth(0),
				)
				ui.Row().Style(
					s.Align(s.Center),
					s.Gap(float32(r.ControlRadius)),
					s.NoShrink(true),
				).Children(func() {
					if spec.BaseLabel != "" && spec.HeadLabel != "" {
						kit.Badge(kit.BadgeProps{
							Tokens: t,
							Text:   spec.BaseLabel + " \u2192 " + spec.HeadLabel,
							Tone:   kit.BadgeMuted,
						})
					}
					if spec.Truncated {
						kit.Badge(kit.BadgeProps{
							Tokens: t,
							Text:   t.T(i18n.KeyDeclarativeTruncated),
							Tone:   kit.BadgeWarning,
						})
					}
					kit.DiffStatsBadge(t, spec.Additions, spec.Deletions)
				})
			})

			if ds != nil {
				ui.Box().Label("Declarative Diff Body").Style(
					s.Width(s.Fill),
					s.MaxHeight(diffMaxBodyHeightPX),
					s.Overflow(s.Scroll),
				).Children(func() {
					editor.DiffView(ds).Style(
						s.Width(s.Fill),
						s.MinWidth(0),
					)
				})
				return
			}

			renderUnifiedDiffFallbackLines(t, spec.UnifiedDiff)
		})
	})

	return root
}

func renderUnifiedDiffFallbackLines(t kit.Tokens, unified string) {
	p := t.Palette
	dp := kit.ResolveDiffPalette(t)
	r := t.Ruler
	pad := float32(r.PanelRadius)

	if strings.TrimSpace(unified) == "" {
		ui.Text(t.T(i18n.KeyDeclarativeNoTextualDiffAvailable)).Style(
			kit.ApplyUIFont(t.UIFont),
			s.TextColor(kit.Color(p.TextSub)),
			s.Padding(pad),
		)
		return
	}

	col := ui.Column().Style(s.Width(s.Fill), s.Padding(float32(r.ControlRadius), 0))
	col.Children(func() {
		for _, raw := range strings.Split(unified, "\n") {
			line := strings.TrimSuffix(raw, "\r")
			bg := p.Raw.Background
			fg := p.TextMain
			switch {
			case strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
				bg = dp.AddedLine
			case strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---"):
				bg = dp.RemovedLine
			case strings.HasPrefix(line, "@@ "):
				bg = p.Surface1
				fg = p.TextSub
			}
			ui.Row().Style(
				s.Width(s.Fill),
				s.Padding(1, pad),
				s.Background(kit.Color(bg)),
			).Children(func() {
				ui.Text(line).Style(
					kit.ApplyTerminalFont(t.TerminalFont),
					s.TextColor(kit.Color(fg)),
				)
			})
		}
	})
}

func buildDeclarativeDiffState(spec viewsv1.DiffSpec, tokens kit.Tokens) *editor.DiffState {
	if strings.TrimSpace(spec.UnifiedDiff) == "" {
		return nil
	}
	ds := &editor.DiffState{
		Layout:         editor.DiffUnified,
		Editable:       false,
		Inline:         editor.DiffInlineWordAlt,
		Indicators:     editor.DiffSolidBars,
		FitContent:     true,
		KeepScrollbars: false,
	}
	applyDiffTheme(ds, tokens)

	fp, ok := ParseUnifiedPatchForDisplay(spec.Path, spec.UnifiedDiff)
	if !ok {
		return nil
	}
	ds.SetPatch(fp)
	return ds
}

func applyDiffTheme(ds *editor.DiffState, tokens kit.Tokens) {
	if ds == nil {
		return
	}
	t := kit.ResolveTokens(tokens)
	normTerm := kit.NormalizeTerminalFont(t.TerminalFont)
	ds.Font = editor.Font{
		Family: normTerm.Family,
		Size:   normTerm.Size,
	}
	ds.LineHeight = normTerm.LineHeight
	ds.Theme = BuildDiffEditorTheme(t)
	ApplyFlatDiffSeparator(ds, t)
}

// NewUnifiedDiffState creates a read-only unified DiffState styled with flat Option-C separators.
func NewUnifiedDiffState(
	tokens kit.Tokens,
	et *editor.Theme,
	fontFamily string,
	fontSize float32,
	inline editor.DiffInline,
) *editor.DiffState {
	t := kit.ResolveTokens(tokens)
	normTerm := kit.NormalizeTerminalFont(t.TerminalFont)
	if fontFamily == "" {
		fontFamily = normTerm.Family
	}
	if fontSize <= 0 {
		fontSize = normTerm.Size
	}
	ds := &editor.DiffState{
		Layout:         editor.DiffUnified,
		Editable:       false,
		Inline:         inline,
		Indicators:     editor.DiffClassic,
		FitContent:     true,
		KeepScrollbars: false,
		Font:           editor.Font{Family: fontFamily, Size: fontSize},
		LineHeight:     normTerm.LineHeight,
		Theme:          et,
	}
	ApplyFlatDiffSeparator(ds, t)
	return ds
}

// ApplyFlatDiffSeparator configures Option-C semantic omitted-lines separators and hides the leading hunk header.
func ApplyFlatDiffSeparator(ds *editor.DiffState, tokens kit.Tokens) {
	if ds == nil {
		return
	}
	ds.HideFirstPatchHeader = true
	ds.SeparatorHeight = FlatDiffSeparatorHeight
	ds.RenderSeparator = RenderFlatDiffSeparator(tokens)
}

func parseHunkHeaderMeta(raw string) (section string, startLine int) {
	hdr := strings.TrimSpace(raw)
	if !strings.HasPrefix(hdr, "@@") {
		return hdr, 0
	}
	rest := strings.TrimSpace(hdr[2:])
	end := strings.Index(rest, "@@")
	if end < 0 {
		return "", 0
	}
	rangePart := strings.TrimSpace(rest[:end])
	section = strings.TrimSpace(rest[end+2:])
	if plusIdx := strings.IndexByte(rangePart, '+'); plusIdx >= 0 {
		numPart := rangePart[plusIdx+1:]
		if endNum := strings.IndexAny(numPart, ", \t"); endNum >= 0 {
			numPart = numPart[:endNum]
		}
		if n, err := strconv.Atoi(numPart); err == nil && n > 0 {
			startLine = n
		}
	}
	return section, startLine
}

// RenderFlatDiffSeparator builds an Option-C semantic omitted-lines bar with zero raw @@ syntax.
func RenderFlatDiffSeparator(tokens kit.Tokens) func(sep ui.Element, ds *editor.DiffSeparator) {
	t := kit.ResolveTokens(tokens)
	p := t.Palette
	r := t.Ruler
	sepW := float32(r.PanelSeparatorWidth)
	captionSize := max(kit.CompactFontSize(t.UIFont), 11.5)
	bgAttr := s.Background(kit.ChatSurface(p))
	hoverAttr := s.Hover(s.Background(kit.ChatSurfaceHover(p)))
	borderColAttr := s.BorderColor(kit.Color(p.Outline))
	iconColAttr := s.TextColor(kit.Color(p.TextHint))
	textStyleAttr := s.Of(
		kit.ApplyUIFont(t.UIFont),
		s.FontSize(captionSize),
		kit.TabularStyle(),
		s.TextColor(kit.Color(p.TextSub)),
		s.SingleLine(true),
	)
	iconBoxAttr := s.Of(
		s.Width(28),
		s.Align(s.Center),
		s.Justify(s.Center),
		iconColAttr,
		s.NoShrink(true),
	)
	barBaseAttr := s.Of(
		s.Grow(1),
		s.MinHeight(FlatDiffSeparatorHeight),
		s.Height(s.Fill),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(0, 10),
		bgAttr,
		borderColAttr,
	)
	barExpandAttr := s.Of(s.Cursor(s.CursorPointer), hoverAttr)
	nextDiffLabel := t.T(i18n.KeyReviewNextDiffChange)

	return func(sep ui.Element, ds *editor.DiffSeparator) {
		hdr := strings.TrimSpace(ds.Header)
		if ds.Blank || (ds.Lines == 0 && hdr == "") {
			sep.Style(s.Height(0), s.Overflow(s.Clip))
			return
		}
		topBorder := sepW
		if ds.First {
			topBorder = 0
		}
		sep.Style(s.Padding(0))
		var label string
		expandable := ds.Lines > 0
		if expandable {
			label = t.Tf(i18n.KeyReviewExpandDUnmodifiedLines, ds.Lines)
		} else {
			section, startLine := parseHunkHeaderMeta(hdr)
			if ds.SkippedLines > 0 {
				label = t.Tf(i18n.KeyReviewOmittedDUnmodifiedLines, ds.SkippedLines)
				if section != "" {
					label += "  \u00b7  " + section
				}
			} else {
				label = nextDiffLabel
				if section != "" {
					label += "  \u00b7  " + section
				} else if startLine > 0 {
					label += "  \u00b7  L" + strconv.Itoa(startLine)
				}
			}
		}
		sep.Label(label)
		bar := ui.Row().Style(barBaseAttr, s.BorderWidth(topBorder, 0, sepW, 0))
		if expandable {
			bar.Style(barExpandAttr).OnClick(ds.ExpandAll)
		}
		bar.Children(func() {
			ui.Box().Style(iconBoxAttr).Children(func() {
				icons.Render(icons.ChevronDown, 11)
			})
			ui.Text(label).Style(textStyleAttr)
		})
	}
}

// ParseUnifiedPatchForDisplay parses unified diffs strictly first, falling back to a
// resilient multi-hunk parser for trimmed or truncated patches so DiffView always renders.
func ParseUnifiedPatchForDisplay(filePath, patch string) (editor.FilePatch, bool) {
	if strings.TrimSpace(patch) == "" {
		return editor.FilePatch{}, false
	}
	if !strings.Contains(patch, "\n... [") {
		if files, err := editor.ParsePatch(patch); err == nil && len(files) > 0 {
			fp := files[0]
			if len(files) > 1 {
				total := 0
				for _, f := range files {
					total += len(f.Hunks)
				}
				merged := make([]editor.PatchHunk, 0, total)
				for _, f := range files {
					merged = append(merged, f.Hunks...)
				}
				fp.Hunks = merged
			}
			if len(fp.Hunks) > 0 {
				if fp.NewName == "" {
					fp.NewName = filePath
				}
				if fp.OldName == "" {
					fp.OldName = filePath
				}
				return fp, true
			}
		}
	}
	return parseLenientUnifiedPatch(filePath, patch)
}

func parseLenientUnifiedPatch(path, unified string) (editor.FilePatch, bool) {
	fp := editor.FilePatch{OldName: path, NewName: path}
	var curLines []string
	curSection := ""
	hasExplicitStart := false
	curOldStart, curNewStart := 1, 1
	nextOldLine, nextNewLine := 1, 1

	flush := func() {
		if len(curLines) == 0 {
			return
		}
		oldCount, newCount := 0, 0
		for _, l := range curLines {
			if l == "" || l[0] == '\\' {
				continue
			}
			switch l[0] {
			case '+':
				newCount++
			case '-':
				oldCount++
			default:
				oldCount++
				newCount++
			}
		}
		oldStart, newStart := nextOldLine, nextNewLine
		if hasExplicitStart {
			oldStart, newStart = curOldStart, curNewStart
		}
		fp.Hunks = append(fp.Hunks, editor.PatchHunk{
			OldStart: oldStart,
			OldLines: oldCount,
			NewStart: newStart,
			NewLines: newCount,
			Section:  curSection,
			Lines:    curLines,
		})
		nextOldLine = oldStart + max(oldCount, 1)
		nextNewLine = newStart + max(newCount, 1)
		curLines = nil
		curSection = ""
		hasExplicitStart = false
	}

	rest := unified
	if strings.HasSuffix(rest, "\n") {
		rest = rest[:len(rest)-1]
	}
	for {
		var raw string
		nl := strings.IndexByte(rest, '\n')
		if nl < 0 {
			raw = rest
		} else {
			raw = rest[:nl]
		}
		line := strings.TrimSuffix(raw, "\r")
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "diff --git "):
			flush()
			goto nextLine
		case strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ "):
			if len(curLines) == 0 {
				goto nextLine
			}
			flush()
			goto nextLine
		case strings.HasPrefix(line, "@@"):
			flush()
			if os, ns, sec, ok := parseSimpleHunkHeader(line); ok {
				curOldStart, curNewStart, curSection, hasExplicitStart = os, ns, sec, true
			} else {
				curSection = strings.TrimSpace(strings.Trim(line, "@"))
			}
			goto nextLine
		case strings.HasPrefix(trimmed, "... [") && strings.HasSuffix(trimmed, "] ..."):
			flush()
			curSection = strings.TrimSpace(strings.Trim(trimmed, ". "))
			goto nextLine
		}
		switch {
		case len(line) > 0 && (line[0] == '+' || line[0] == '-' || line[0] == ' ' || line[0] == '\\'):
			curLines = append(curLines, line)
		case line == "":
			if len(curLines) > 0 {
				curLines = append(curLines, " ")
			}
		}
	nextLine:
		if nl < 0 {
			break
		}
		rest = rest[nl+1:]
	}
	flush()
	if len(fp.Hunks) == 0 {
		return editor.FilePatch{}, false
	}
	return fp, true
}

func parseSimpleHunkHeader(header string) (oldStart, newStart int, section string, ok bool) {
	if !strings.HasPrefix(header, "@@ ") {
		return 0, 0, "", false
	}
	end := strings.Index(header[3:], " @@")
	if end < 0 {
		return 0, 0, "", false
	}
	body := strings.TrimSpace(header[3 : 3+end])
	p0, rem, found := strings.Cut(body, " ")
	if !found {
		return 0, 0, "", false
	}
	p1 := strings.TrimLeft(rem, " \t")
	if sp := strings.IndexAny(p1, " \t"); sp >= 0 {
		p1 = p1[:sp]
	}
	if !strings.HasPrefix(p0, "-") || !strings.HasPrefix(p1, "+") {
		return 0, 0, "", false
	}
	oStr, _, _ := strings.Cut(p0[1:], ",")
	nStr, _, _ := strings.Cut(p1[1:], ",")
	o, errO := strconv.Atoi(oStr)
	n, errN := strconv.Atoi(nStr)
	if errO != nil || errN != nil {
		return 0, 0, "", false
	}
	return max(o, 1), max(n, 1), strings.TrimSpace(header[3+end+3:]), true
}
