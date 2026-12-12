package declarative

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/syntax"
)

const diffMaxBodyHeightPX float32 = 1000

// BuildMarkdownTheme derives a MyGo *markdown.Theme strictly from NeoWarp
// semantic palette tokens and independent UI/terminal fonts (zero hardcoded
// RGB/hex color literals).
func BuildMarkdownTheme(tokens kit.Tokens) *markdown.Theme {
	t := kit.ResolveTokens(tokens)
	p := t.Palette
	r := t.Ruler
	uiFont := kit.NormalizeUIFont(t.UIFont)
	termFont := kit.NormalizeTerminalFont(t.TerminalFont)

	cc := &markdown.CodeColors{
		Text: kit.Color(p.Raw.Foreground.Solid()),
	}
	cc.Tokens[syntax.TokenKeyword].Color = kit.Color(p.Raw.ANSI.Normal.Magenta.Solid())
	cc.Tokens[syntax.TokenOperator].Color = kit.Color(p.Raw.ANSI.Normal.Cyan.Solid())
	cc.Tokens[syntax.TokenType].Color = kit.Color(p.Raw.ANSI.Normal.Yellow.Solid())
	cc.Tokens[syntax.TokenFunction].Color = kit.Color(p.Raw.ANSI.Normal.Blue.Solid())
	cc.Tokens[syntax.TokenMeta].Color = kit.Color(p.Raw.ANSI.Bright.Magenta.Solid())
	cc.Tokens[syntax.TokenProperty].Color = kit.Color(p.Raw.ANSI.Bright.Cyan.Solid())
	cc.Tokens[syntax.TokenConstant].Color = kit.Color(p.Raw.ANSI.Bright.Blue.Solid())
	cc.Tokens[syntax.TokenNumber].Color = kit.Color(p.Raw.ANSI.Bright.Yellow.Solid())
	cc.Tokens[syntax.TokenAttribute].Color = kit.Color(p.Raw.ANSI.Normal.Cyan.Solid())
	cc.Tokens[syntax.TokenString].Color = kit.Color(p.Raw.ANSI.Normal.Green.Solid())
	cc.Tokens[syntax.TokenEscape].Color = kit.Color(p.Raw.ANSI.Bright.Yellow.Solid())
	cc.Tokens[syntax.TokenRegexp].Color = kit.Color(p.Raw.ANSI.Bright.Green.Solid())
	cc.Tokens[syntax.TokenTag].Color = kit.Color(p.Raw.ANSI.Normal.Red.Solid())
	cc.Tokens[syntax.TokenComment].Color = kit.Color(p.TextHint)
	cc.Tokens[syntax.TokenHeading].Color = kit.Color(p.Raw.Accent.Solid())
	cc.Tokens[syntax.TokenHeading].Bold = true
	cc.Tokens[syntax.TokenLink].Color = kit.Color(p.Raw.Accent.Solid())
	cc.Tokens[syntax.TokenCode].Color = kit.Color(p.Raw.ANSI.Normal.Green.Solid())
	cc.Tokens[syntax.TokenInserted].Color = kit.Color(p.Raw.ANSI.Normal.Green.Solid())
	cc.Tokens[syntax.TokenDeleted].Color = kit.Color(p.Raw.ANSI.Normal.Red.Solid())
	cc.Tokens[syntax.TokenInvalid].Color = kit.Color(p.StatusError)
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
		Link:           kit.Color(p.Raw.Accent.Solid()),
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
			kit.Color(p.Raw.Accent.Solid()),
			kit.Color(p.StatusGreen),
			kit.Color(p.Raw.ANSI.Normal.Magenta.Solid()),
			kit.Color(p.StatusWarning),
			kit.Color(p.StatusError),
		},
		Rule:                kit.Color(p.Outline),
		CodeBlockBackground: kit.Color(p.Surface1),
		CodeBlockBorder:     kit.Color(p.Outline),
		CodeBlockRadius:     float32(r.ControlRadius),
		CodeBlockPadding:    0.75,
		CodeColors:          cc,
		TableBorder:         kit.Color(p.Outline),
		TableHeader:         kit.Color(p.Surface2),
		TableStripe:         kit.Color(p.Surface1),
		TableCellPadding:    [2]float32{0.6, 0.4},
		TableMaxColumn:      24,
		Mark:                kit.Color(p.AccentOverlay),
		Checkbox:            kit.Color(p.Raw.Accent.Solid()),
	}
	return mt
}

func renderMarkdownView(rc RenderContext) ui.Element {
	spec, ok := rc.Spec.(viewsv1.MarkdownSpec)
	if !ok {
		return renderMissingNotice(rc.Tokens, "Invalid Markdown view payload")
	}

	t := kit.ResolveTokens(rc.Tokens)
	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius) * 2
	opts := &markdown.Options{
		Theme:              BuildMarkdownTheme(t),
		PreserveLineBreaks: true,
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
		// Static Markdown content (with oversize single-block downgrade protection).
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

		// Live independent append-only streaming channel bound to markdown.Stream.
		if streamBuf != nil {
			markdown.Stream(streamBuf.MarkdownSignal(), streamBuf.DoneSignal(), opts).Style(
				s.Width(s.Fill),
			)
			ui.Dynamic(func() {
				_ = streamBuf.VersionSignal().Get()
				segs := streamBuf.Segments()
				for i, seg := range segs {
					if seg.Kind == SegmentPlainDowngraded {
						renderDowngradedPlainSegment(t, seg, i)
					}
				}
			})
		}

		if spec.Content == "" && streamBuf == nil {
			ui.Text("Empty markdown document").Style(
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
		s.Padding(pad),
		s.Gap(float32(r.ControlRadius)),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(p.StatusWarning)),
		s.Radius(float32(r.ControlRadius)),
	)
	card.Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(pad),
		).Children(func() {
			kit.Badge(kit.BadgeProps{
				Tokens: t,
				Text:   "Plain Text Fallback",
				Tone:   kit.BadgeWarning,
			})
			reason := seg.DowngradedReason
			if reason == "" {
				reason = "Oversize block downgraded for 60Hz responsiveness"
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

// ResolveDiffPalette returns the active Codex CLI diff palette derived from
// tokens.Palette.Diff (falling back to luminance selection when zero-valued).
func ResolveDiffPalette(tokens kit.Tokens) theme.DiffPalette {
	dp := tokens.Palette.Diff
	if dp.AddedLine.A == 0 || dp.RemovedLine.A == 0 || dp.AddedInline.A == 0 || dp.RemovedInline.A == 0 {
		return theme.SelectDiffPalette(tokens.Palette.Raw.Background)
	}
	return dp
}

// BuildDiffEditorTheme builds an *editor.Theme for declarative Diff views
// strictly from NeoWarp semantic palette tokens and Codex CLI DiffPalette.
func BuildDiffEditorTheme(tokens kit.Tokens) *editor.Theme {
	t := kit.ResolveTokens(tokens)
	p := t.Palette
	dp := ResolveDiffPalette(t)

	uiTheme := theme.ToUIThemeWithRuler(p, t.Ruler)
	kit.ApplyUIFontTheme(uiTheme, t.UIFont)

	et := theme.ToEditorTheme(p, uiTheme)
	addBadge, removeBadge, replaceBadge := p.DiffBadgeColors()

	et.Background = kit.Color(p.Raw.Background.Solid())
	et.Text = kit.Color(p.Raw.Foreground.Solid())
	et.LineNumber = kit.Color(p.TextHint)
	et.ActiveLineNumber = kit.Color(p.TextMain)
	et.ActiveLine = kit.Color(p.Surface1)
	et.Selection = kit.Color(p.TextSelection)
	et.Cursor = kit.Color(p.Raw.EffectiveCursor().Solid())
	et.Added = kit.Color(dp.AddedInline)
	et.Deleted = kit.Color(dp.RemovedInline)
	et.Modified = kit.Color(replaceBadge)
	et.Tokens[editor.TokenInserted].Color = kit.Color(addBadge)
	et.Tokens[editor.TokenDeleted].Color = kit.Color(removeBadge)
	return et
}

func renderDiffView(rc RenderContext) ui.Element {
	spec, ok := rc.Spec.(viewsv1.DiffSpec)
	if !ok {
		return renderMissingNotice(rc.Tokens, "Invalid Diff view payload")
	}

	t := kit.ResolveTokens(rc.Tokens)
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
		s.Background(kit.Color(p.Raw.Background)),
	)

	root.Children(func() {
		card := ui.Column().Style(
			s.Width(s.Fill),
			s.Background(kit.Color(p.Raw.Background)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
			s.Radius(float32(r.ControlRadius)),
			s.Overflow(s.Clip),
		)
		card.Children(func() {
			kit.PanelHeader(kit.PanelHeaderProps{
				Tokens:       t,
				Elevated:     true,
				Path:         spec.Path,
				PathMaxRunes: 52,
				Label:        "Diff file header",
				Actions: func() {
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
							Text:   "Truncated",
							Tone:   kit.BadgeWarning,
						})
					}
					kit.DiffStatsBadge(t, spec.Additions, spec.Deletions)
				},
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
	dp := ResolveDiffPalette(t)
	r := t.Ruler
	pad := float32(r.PanelRadius)

	if strings.TrimSpace(unified) == "" {
		ui.Text("No textual diff available").Style(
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
	t := kit.ResolveTokens(tokens)
	normTerm := kit.NormalizeTerminalFont(t.TerminalFont)
	ds := &editor.DiffState{
		Layout:     editor.DiffUnified,
		Editable:   false,
		Inline:     editor.DiffInlineWordAlt,
		Indicators: editor.DiffBars,
		FitContent: true,
		Font: editor.Font{
			Family: normTerm.Family,
			Size:   normTerm.Size,
		},
		LineHeight: normTerm.LineHeight,
		Theme:      BuildDiffEditorTheme(t),
	}

	if files, err := editor.ParsePatch(spec.UnifiedDiff); err == nil && len(files) > 0 {
		fp := files[0]
		if fp.NewName == "" && spec.Path != "" {
			fp.NewName = spec.Path
		}
		if fp.OldName == "" && spec.Path != "" {
			fp.OldName = spec.Path
		}
		ds.SetPatch(fp)
		return ds
	}

	if fp, ok := parseMinimalUnifiedPatch(spec.Path, spec.UnifiedDiff); ok {
		ds.SetPatch(fp)
		return ds
	}
	return nil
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
}

func parseMinimalUnifiedPatch(path, unified string) (editor.FilePatch, bool) {
	fp := editor.FilePatch{OldName: path, NewName: path}
	var lines []string
	oldStart, newStart := 1, 1
	oldCount, newCount := 0, 0

	for _, raw := range strings.Split(unified, "\n") {
		line := strings.TrimSuffix(raw, "\r")
		if strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ ") || strings.HasPrefix(line, "diff --git ") {
			continue
		}
		if strings.HasPrefix(line, "@@ ") {
			if os, ns, ok := parseSimpleHunkStarts(line); ok {
				oldStart, newStart = os, ns
			}
			continue
		}
		switch {
		case strings.HasPrefix(line, "+"):
			newCount++
			lines = append(lines, line)
		case strings.HasPrefix(line, "-"):
			oldCount++
			lines = append(lines, line)
		case strings.HasPrefix(line, " "):
			oldCount++
			newCount++
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return editor.FilePatch{}, false
	}
	fp.Hunks = []editor.PatchHunk{{
		OldStart: oldStart,
		OldLines: oldCount,
		NewStart: newStart,
		NewLines: newCount,
		Lines:    lines,
	}}
	return fp, true
}

func parseSimpleHunkStarts(header string) (int, int, bool) {
	end := strings.Index(header[3:], " @@")
	if end < 0 {
		return 0, 0, false
	}
	parts := strings.Fields(header[3 : 3+end])
	if len(parts) < 2 || !strings.HasPrefix(parts[0], "-") || !strings.HasPrefix(parts[1], "+") {
		return 0, 0, false
	}
	oStr, _, _ := strings.Cut(parts[0][1:], ",")
	nStr, _, _ := strings.Cut(parts[1][1:], ",")
	o, errO := strconv.Atoi(oStr)
	n, errN := strconv.Atoi(nStr)
	if errO != nil || errN != nil {
		return 0, 0, false
	}
	return max(o, 1), max(n, 1), true
}
