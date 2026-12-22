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

func buildTableCellPieces(
	ct chatTokens,
	opts *markdown.Options,
	d *parser.Document,
	cellIdx int,
	header bool,
) ([]tableCellPiece, bool) {
	in := d.Inlines(cellIdx)
	if len(in) == 0 {
		return []tableCellPiece{{spans: []ui.Span{{Text: ""}}}}, false
	}
	markCol := ct.FindMatchBG
	if opts != nil && opts.Theme != nil && opts.Theme.Mark.IsSet() {
		markCol = opts.Theme.Mark
	}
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
		attrs := make([]s.Attr, 0, 6)
		if sc.bold || header {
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
		} else if sc.bold || header {
			attrs = append(attrs, s.TextColor(ct.StrongInk))
		}
		if sc.mark {
			attrs = append(attrs, s.Background(markCol), s.Radius(2))
		}
		sp := ui.Span{Text: text, Style: s.Of(attrs...)}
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

func buildTableCellSpans(
	ct chatTokens,
	opts *markdown.Options,
	d *parser.Document,
	cellIdx int,
	header bool,
) []ui.Span {
	pieces, _ := buildTableCellPieces(ct, opts, d, cellIdx, header)
	var out []ui.Span
	for _, pc := range pieces {
		out = append(out, pc.spans...)
	}
	if len(out) == 0 {
		out = append(out, ui.Span{Text: ""})
	}
	return out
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
	opts *markdown.Options,
	d *parser.Document,
	cellIdx int,
	header bool,
	align s.Alignment,
) {
	ink := ct.BodyInk
	if header {
		ink = ct.StrongInk
	}
	pieces, hasRich := buildTableCellPieces(ct, opts, d, cellIdx, header)
	textStyle := []s.Attr{
		ct.sansStyle(ct.UISize, s.Regular),
		s.LineHeight(1.42),
		s.TextColor(ink),
		s.TextAlign(align),
	}
	if !hasRich {
		var spans []ui.Span
		if len(pieces) > 0 {
			spans = pieces[0].spans
		} else {
			spans = []ui.Span{{Text: ""}}
		}
		ui.Spans(spans).Style(append(textStyle, s.Width(s.Fill))...)
		return
	}
	richStyle := append(textStyle, s.MaxWidth(s.Percent(100)), s.AlignSelf(align))
	if align != s.Start {
		richStyle = append(richStyle, s.Width(s.Fill))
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
	}).Style(richStyle...)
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
	renderGrid := func() {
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
		ui.Column().Role(ui.RoleTable).Style(gridAttrs...).Children(func() {
			for ri, tr := range rows {
				rowAttrs := []s.Attr{
					s.Width(s.Fill),
					s.Align(s.Stretch),
				}
				if tr.header {
					rowAttrs = append(rowAttrs, s.Background(ct.CodeBG))
				}
				if ri > 0 {
					rowAttrs = append(rowAttrs, s.BorderWidth(ct.BorderWidth, 0, 0, 0), s.BorderColor(ct.HairlineSubtle))
				}
				ui.Row().Role(ui.RoleRow).Style(rowAttrs...).Children(func() {
					for ci := 0; ci < cols; ci++ {
						role := ui.RoleCell
						if tr.header {
							role = ui.RoleColumnHeader
						}
						cellAttrs := []s.Attr{
							s.Grow(weights[ci]),
							s.MinWidth(0),
							s.Padding(6, 8),
						}
						if needScrollX {
							cellAttrs[1] = s.MinWidth(84)
						}
						if ci > 0 {
							cellAttrs = append(cellAttrs, s.BorderWidth(0, 0, 0, ct.BorderWidth), s.BorderColor(ct.HairlineSubtle))
						}
						align := s.Start
						if ci < len(tb.Align) {
							switch tb.Align[ci] {
							case parser.AlignCenter:
								align = s.Center
							case parser.AlignRight:
								align = s.End
							}
						}
						ui.Box().Role(role).Style(cellAttrs...).Children(func() {
							if ci < len(tr.cells) {
								renderTableCellRich(ct, opts, d, tr.cells[ci], tr.header, align)
								return
							}
							ink := ct.BodyInk
							if tr.header {
								ink = ct.StrongInk
							}
							ui.Spans([]ui.Span{{Text: ""}}).Style(
								ct.sansStyle(ct.UISize, s.Regular),
								s.LineHeight(1.42),
								s.TextColor(ink),
								s.TextAlign(align),
								s.Width(s.Fill),
							)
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
