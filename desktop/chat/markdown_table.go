package chat

import (
	"strings"

	"github.com/Rycen7822/NeoWarp/desktop/kit"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
)

func estimateTableCellWeight(text string) float32 {
	var w float32
	for _, r := range text {
		if r > 0x7F {
			w += 1.75
		} else {
			w += 1.0
		}
	}
	return w
}

type tableCellPiece struct {
	spans    []ui.Span
	linkDest string
	mathObj  *markdown.InlineObject
}

type tableStyleCache struct {
	grid           s.Attr
	headerRow      s.Attr
	bodyRow        s.Attr
	bodyRowBorder  s.Attr
	cols           []s.Attr
	plainBody      [3]s.Attr
	plainHeader    [3]s.Attr
	richBody       [3]s.Attr
	richHeader     [3]s.Attr
	spanHeader     s.Attr
	spanBold       s.Attr
	spanCode       s.Attr
	spanHeaderCode s.Attr
	spanLink       s.Attr
	spanHeaderLink s.Attr
	markCol        s.Color
}

func alignSlot(align s.Alignment) int {
	switch align {
	case s.Center:
		return 1
	case s.End:
		return 2
	default:
		return 0
	}
}

func newTableStyleCache(
	ct chatTokens,
	opts *markdown.Options,
	weights []float32,
	needScrollX bool,
) tableStyleCache {
	markCol := ct.FindMatchBG
	if opts != nil && opts.Theme != nil && opts.Theme.Mark.IsSet() {
		markCol = opts.Theme.Mark
	}
	gridAttrs := []s.Attr{
		s.Width(s.Fill),
		s.Radius(ChatRadiusMD),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(ct.HairlineSubtle),
		s.Overflow(s.Clip),
	}
	if needScrollX {
		gridAttrs = append(gridAttrs, s.MinWidth(s.Percent(100)))
	}
	cols := make([]s.Attr, len(weights))
	minW := s.MinWidth(0)
	if needScrollX {
		minW = s.MinWidth(84)
	}
	for ci, w := range weights {
		if ci > 0 {
			cols[ci] = s.Of(
				s.Grow(w), minW, s.Padding(6, 8),
				s.BorderWidth(0, 0, 0, ct.BorderWidth),
				s.BorderColor(ct.HairlineSubtle),
			)
		} else {
			cols[ci] = s.Of(s.Grow(w), minW, s.Padding(6, 8))
		}
	}
	sc := tableStyleCache{
		grid:          s.Of(gridAttrs...),
		headerRow:     s.Of(s.Width(s.Fill), s.Align(s.Stretch), s.Background(ct.CodeBG)),
		bodyRow:       s.Of(s.Width(s.Fill), s.Align(s.Stretch)),
		bodyRowBorder: s.Of(s.Width(s.Fill), s.Align(s.Stretch), s.BorderWidth(ct.BorderWidth, 0, 0, 0), s.BorderColor(ct.HairlineSubtle)),
		cols:          cols,
		spanHeader:    s.Of(s.FontWeight(s.Semibold), s.TextColor(ct.StrongInk)),
		spanBold:      s.Of(s.FontWeight(s.Semibold), s.TextColor(ct.StrongInk)),
		spanCode:      s.Of(ct.monoStyle(ct.CodeSize), s.Background(ct.InlineCodeBG), s.Radius(3)),
		spanHeaderCode: s.Of(
			s.FontWeight(s.Semibold), ct.monoStyle(ct.CodeSize),
			s.Background(ct.InlineCodeBG), s.Radius(3), s.TextColor(ct.StrongInk),
		),
		spanLink:       s.Of(s.TextColor(ct.LinkInk)),
		spanHeaderLink: s.Of(s.FontWeight(s.Semibold), s.TextColor(ct.LinkInk)),
		markCol:        markCol,
	}
	aligns := [3]s.Alignment{s.Start, s.Center, s.End}
	bodySans := ct.sansStyle(ct.UISize, s.Regular)
	headSans := ct.sansStyle(ct.UISize, s.Semibold)
	for i, al := range aligns {
		sc.plainBody[i] = s.Of(bodySans, s.LineHeight(1.42), s.TextColor(ct.BodyInk), s.TextAlign(al), s.Width(s.Fill))
		sc.plainHeader[i] = s.Of(headSans, s.LineHeight(1.42), s.TextColor(ct.StrongInk), s.TextAlign(al), s.Width(s.Fill))
		if al == s.Start {
			sc.richBody[i] = s.Of(bodySans, s.LineHeight(1.42), s.TextColor(ct.BodyInk), s.TextAlign(al), s.MaxWidth(s.Percent(100)), s.AlignSelf(al))
			sc.richHeader[i] = s.Of(bodySans, s.LineHeight(1.42), s.TextColor(ct.StrongInk), s.TextAlign(al), s.MaxWidth(s.Percent(100)), s.AlignSelf(al))
		} else {
			sc.richBody[i] = s.Of(
				bodySans, s.LineHeight(1.42), s.TextColor(ct.BodyInk), s.TextAlign(al),
				s.MaxWidth(s.Percent(100)), s.AlignSelf(al), s.Width(s.Fill),
			)
			sc.richHeader[i] = s.Of(
				bodySans, s.LineHeight(1.42), s.TextColor(ct.StrongInk), s.TextAlign(al),
				s.MaxWidth(s.Percent(100)), s.AlignSelf(al), s.Width(s.Fill),
			)
		}
	}
	return sc
}

func plainTableCellText(in []parser.Inline) (string, bool) {
	if len(in) == 0 {
		return "", true
	}
	if len(in) == 1 && in[0].Kind == parser.Text {
		return in[0].Text, true
	}
	total := 0
	for k := 0; k < len(in); k = in[k].Next {
		switch in[k].Kind {
		case parser.Text:
			total += len(in[k].Text)
		case parser.SoftBreak, parser.LineBreak:
			total++
		default:
			return "", false
		}
	}
	var b strings.Builder
	b.Grow(total)
	for k := 0; k < len(in); k = in[k].Next {
		switch in[k].Kind {
		case parser.Text:
			b.WriteString(in[k].Text)
		case parser.SoftBreak:
			b.WriteByte(' ')
		case parser.LineBreak:
			b.WriteByte('\n')
		}
	}
	return b.String(), true
}

func buildTableCellPieces(
	ct chatTokens,
	tsc *tableStyleCache,
	opts *markdown.Options,
	d *parser.Document,
	cellIdx int,
	header bool,
) ([]tableCellPiece, bool) {
	in := d.Inlines(cellIdx)
	if len(in) == 0 {
		return []tableCellPiece{{spans: []ui.Span{{Text: ""}}}}, false
	}
	markCol := tsc.markCol
	var pieces []tableCellPiece
	hasRich := false
	type spanCtx struct {
		bold     bool
		italic   bool
		strike   bool
		code     bool
		mark     bool
		linkDest string
	}
	addSpan := func(text string, sc spanCtx) {
		if text == "" {
			return
		}
		var spanStyle s.Attr
		bold := sc.bold || header
		switch {
		case !sc.italic && !sc.strike && !sc.mark && !sc.code && sc.linkDest == "":
			if bold {
				spanStyle = tsc.spanBold
			}
		case !sc.italic && !sc.strike && !sc.mark && sc.code && sc.linkDest == "":
			if bold {
				spanStyle = tsc.spanHeaderCode
			} else {
				spanStyle = tsc.spanCode
			}
		case !sc.italic && !sc.strike && !sc.mark && !sc.code && sc.linkDest != "":
			if bold {
				spanStyle = tsc.spanHeaderLink
			} else {
				spanStyle = tsc.spanLink
			}
		default:
			attrs := make([]s.Attr, 0, 6)
			if bold {
				attrs = append(attrs, s.FontWeight(s.Semibold))
			}
			if sc.italic {
				attrs = append(attrs, s.Italic(true))
			}
			if sc.strike {
				attrs = append(attrs, s.Strikethrough(true))
			}
			if sc.code {
				attrs = append(attrs, ct.monoStyle(ct.CodeSize))
				if !sc.mark {
					attrs = append(attrs, s.Background(ct.InlineCodeBG), s.Radius(3))
				}
			}
			if sc.linkDest != "" {
				attrs = append(attrs, s.TextColor(ct.LinkInk))
			} else if bold {
				attrs = append(attrs, s.TextColor(ct.StrongInk))
			}
			if sc.mark {
				attrs = append(attrs, s.Background(markCol), s.Radius(2))
			}
			spanStyle = s.Of(attrs...)
		}
		sp := ui.Span{Text: text, Style: spanStyle}
		if sc.linkDest != "" {
			hasRich = true
		}
		if n := len(pieces); n > 0 && pieces[n-1].mathObj == nil && pieces[n-1].linkDest == sc.linkDest {
			pieces[n-1].spans = append(pieces[n-1].spans, sp)
			return
		}
		pieces = append(pieces, tableCellPiece{spans: []ui.Span{sp}, linkDest: sc.linkDest})
	}
	var htmlStack []string
	applyHTML := func(sc spanCtx) spanCtx {
		for _, tag := range htmlStack {
			switch tag {
			case "mark":
				sc.mark = true
			case "b", "strong":
				sc.bold = true
			case "i", "em":
				sc.italic = true
			case "code", "kbd", "samp":
				sc.code = true
			case "s", "del", "strike":
				sc.strike = true
			}
		}
		return sc
	}
	var walk func(from, to int, sc spanCtx)
	walk = func(from, to int, sc spanCtx) {
		for k := from; k < to; k = in[k].Next {
			n := &in[k]
			switch n.Kind {
			case parser.Text:
				addSpan(n.Text, applyHTML(sc))
			case parser.SoftBreak:
				addSpan(" ", applyHTML(sc))
			case parser.LineBreak:
				addSpan("\n", applyHTML(sc))
			case parser.Code:
				cs := applyHTML(sc)
				cs.code = true
				addSpan(n.Text, cs)
			case parser.Strong:
				cs := sc
				cs.bold = true
				walk(k+1, n.Next, cs)
			case parser.Emphasis:
				cs := sc
				cs.italic = true
				walk(k+1, n.Next, cs)
			case parser.Strikethrough:
				cs := sc
				cs.strike = true
				walk(k+1, n.Next, cs)
			case parser.Link:
				cs := sc
				cs.linkDest = n.Dest
				if cs.linkDest == "" {
					cs.linkDest = "#"
				}
				walk(k+1, n.Next, cs)
			case parser.Math:
				if opts != nil && opts.InlineMath != nil {
					if obj, ok := opts.InlineMath(n.Text, ct.UISize); ok && obj.Width > 0 {
						hasRich = true
						cp := obj
						pieces = append(pieces, tableCellPiece{mathObj: &cp, linkDest: sc.linkDest})
						continue
					}
				}
				cs := applyHTML(sc)
				cs.code = true
				addSpan(n.Text, cs)
			case parser.HTML:
				raw := strings.TrimSpace(n.Text)
				low := strings.ToLower(strings.Trim(raw, "<>/ \t\n"))
				if sp := strings.IndexAny(low, " \t\n"); sp >= 0 {
					low = low[:sp]
				}
				if low == "br" {
					addSpan("\n", applyHTML(sc))
					continue
				}
				switch low {
				case "mark", "b", "strong", "i", "em", "code", "kbd", "samp", "s", "del", "strike":
					if strings.HasPrefix(raw, "</") {
						for idx := len(htmlStack) - 1; idx >= 0; idx-- {
							if htmlStack[idx] == low {
								htmlStack = append(htmlStack[:idx], htmlStack[idx+1:]...)
								break
							}
						}
					} else if !strings.HasSuffix(raw, "/>") {
						htmlStack = append(htmlStack, low)
					}
				default:
					addSpan(n.Text, applyHTML(sc))
				}
			default:
				if txt := parser.PlainText(in[k:n.Next]); txt != "" {
					addSpan(txt, applyHTML(sc))
				}
			}
		}
	}
	walk(0, len(in), spanCtx{})
	if len(pieces) == 0 {
		pieces = append(pieces, tableCellPiece{spans: []ui.Span{{Text: ""}}})
	}
	return pieces, hasRich
}

func followTableCellLink(opts *markdown.Options, dest string) {
	if dest == "" || dest == "#" {
		return
	}
	if opts != nil && opts.OnLink != nil {
		opts.OnLink(dest)
		return
	}
	if ui.SafeToOpen(dest) {
		if c := ui.Current(); c != nil {
			c.OpenURL(dest)
		}
	}
}

func renderTableCellRich(
	ct chatTokens,
	tsc *tableStyleCache,
	opts *markdown.Options,
	d *parser.Document,
	cellIdx int,
	header bool,
	alignIdx int,
) {
	if plain, ok := plainTableCellText(d.Inlines(cellIdx)); ok {
		if header {
			ui.Text(plain).Style(tsc.plainHeader[alignIdx])
		} else {
			ui.Text(plain).Style(tsc.plainBody[alignIdx])
		}
		return
	}
	pieces, hasRich := buildTableCellPieces(ct, tsc, opts, d, cellIdx, header)
	if !hasRich {
		var spans []ui.Span
		if len(pieces) > 0 {
			spans = pieces[0].spans
		} else {
			spans = []ui.Span{{Text: ""}}
		}
		if header {
			ui.Spans(spans).Style(tsc.plainHeader[alignIdx])
		} else {
			ui.Spans(spans).Style(tsc.plainBody[alignIdx])
		}
		return
	}
	richStyle := tsc.richBody[alignIdx]
	if header {
		richStyle = tsc.richHeader[alignIdx]
	}
	ui.RichText(func() {
		for _, pc := range pieces {
			if pc.mathObj != nil {
				obj := *pc.mathObj
				h := max(obj.Height+obj.Depth, ct.UISize)
				boxAttrs := []s.Attr{s.Width(obj.Width), s.Height(h), s.NoShrink(true)}
				if obj.Depth > 0 {
					boxAttrs = append(boxAttrs, s.BaselineShift(-obj.Depth))
				}
				if pc.linkDest != "" {
					boxAttrs = append(boxAttrs, s.Cursor(s.CursorPointer))
				}
				el := ui.Box().Style(boxAttrs...).Draw(func(p *ui.Painter, r ui.Rect) {
					if obj.Draw != nil {
						obj.Draw(p, r)
					}
				})
				if pc.linkDest != "" {
					dest := pc.linkDest
					el.OnClick(func() { followTableCellLink(opts, dest) })
				}
				continue
			}
			el := ui.Spans(pc.spans)
			if pc.linkDest != "" {
				dest := pc.linkDest
				el.Style(s.Cursor(s.CursorPointer), s.Hover(s.Underline(true)))
				el.OnClick(func() { followTableCellLink(opts, dest) })
			}
		}
	}).Style(richStyle)
}

func renderChatMarkdownTable(t kit.Tokens, opts *markdown.Options, d *parser.Document, i int) bool {
	if d == nil {
		return false
	}
	tb := d.Block(i)
	if tb.Kind != parser.Table || len(tb.Align) == 0 {
		return false
	}
	ct := resolveChatTokens(t, currentMarkdownScale(opts, DefaultFontScale))
	cols := len(tb.Align)
	type tableRowData struct {
		header bool
		cells  []int
	}
	var rows []tableRowData
	weights := make([]float32, cols)
	for k := i + 1; k < tb.Next; k = d.Block(k).Next {
		rb := d.Block(k)
		if rb.Kind != parser.TableRow {
			continue
		}
		cells := make([]int, 0, cols)
		colIdx := 0
		for cell := k + 1; cell < rb.Next && colIdx < cols; cell = d.Block(cell).Next {
			cells = append(cells, cell)
			plain := strings.TrimSpace(parser.PlainText(d.Inlines(cell)))
			w := estimateTableCellWeight(plain)
			if w > weights[colIdx] {
				weights[colIdx] = w
			}
			colIdx++
		}
		rows = append(rows, tableRowData{header: rb.Header, cells: cells})
	}
	if len(rows) == 0 {
		return false
	}
	for ci := range weights {
		weights[ci] = min(max(weights[ci], 8), 34)
	}

	needScrollX := cols > 5
	tsc := newTableStyleCache(ct, opts, weights, needScrollX)
	colAligns := make([]int, cols)
	for ci := 0; ci < cols; ci++ {
		al := s.Start
		if ci < len(tb.Align) {
			switch tb.Align[ci] {
			case parser.AlignCenter:
				al = s.Center
			case parser.AlignRight:
				al = s.End
			}
		}
		colAligns[ci] = alignSlot(al)
	}
	renderGrid := func() {
		ui.Column().Role(ui.RoleTable).Style(tsc.grid).Children(func() {
			for ri, tr := range rows {
				rowStyle := tsc.bodyRow
				if tr.header {
					rowStyle = tsc.headerRow
				} else if ri > 0 {
					rowStyle = tsc.bodyRowBorder
				}
				ui.Row().Role(ui.RoleRow).Style(rowStyle).Children(func() {
					for ci := 0; ci < cols; ci++ {
						role := ui.RoleCell
						if tr.header {
							role = ui.RoleColumnHeader
						}
						alIdx := colAligns[ci]
						ui.Box().Role(role).Style(tsc.cols[ci]).Children(func() {
							if ci < len(tr.cells) {
								renderTableCellRich(ct, &tsc, opts, d, tr.cells[ci], tr.header, alIdx)
								return
							}
							if tr.header {
								ui.Text("").Style(tsc.plainHeader[alIdx])
							} else {
								ui.Text("").Style(tsc.plainBody[alIdx])
							}
						})
					}
				})
			}
		})
	}
	if needScrollX {
		ui.Box().Style(s.Width(s.Fill), s.Overflow(s.ScrollX)).Children(renderGrid)
		return true
	}
	renderGrid()
	return true
}
