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

func buildTableCellSpans(
	ct chatTokens,
	opts *markdown.Options,
	d *parser.Document,
	cellIdx int,
	header bool,
) []ui.Span {
	in := d.Inlines(cellIdx)
	if len(in) == 0 {
		return []ui.Span{{Text: ""}}
	}
	markCol := ct.FindMatchBG
	if opts != nil && opts.Theme != nil && opts.Theme.Mark.IsSet() {
		markCol = opts.Theme.Mark
	}
	var out []ui.Span
	type spanCtx struct {
		bold   bool
		italic bool
		strike bool
		code   bool
		mark   bool
		inLink bool
	}
	add := func(text string, sc spanCtx) {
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
		if sc.inLink {
			attrs = append(attrs, s.TextColor(ct.LinkInk))
		} else if sc.bold || header {
			attrs = append(attrs, s.TextColor(ct.StrongInk))
		}
		if sc.mark {
			attrs = append(attrs, s.Background(markCol), s.Radius(2))
		}
		out = append(out, ui.Span{Text: text, Style: s.Of(attrs...)})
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
				add(n.Text, applyHTML(sc))
			case parser.SoftBreak:
				add(" ", applyHTML(sc))
			case parser.LineBreak:
				add("\n", applyHTML(sc))
			case parser.Code:
				cs := applyHTML(sc)
				cs.code = true
				add(n.Text, cs)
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
				cs.inLink = true
				walk(k+1, n.Next, cs)
			case parser.HTML:
				raw := strings.TrimSpace(n.Text)
				low := strings.ToLower(strings.Trim(raw, "<>/ \t\n"))
				if sp := strings.IndexAny(low, " \t\n"); sp >= 0 {
					low = low[:sp]
				}
				if low == "br" {
					add("\n", applyHTML(sc))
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
					add(n.Text, applyHTML(sc))
				}
			default:
				if txt := parser.PlainText(in[k:n.Next]); txt != "" {
					add(txt, applyHTML(sc))
				}
			}
		}
	}
	walk(0, len(in), spanCtx{})
	if len(out) == 0 {
		out = append(out, ui.Span{Text: ""})
	}
	return out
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
							var spans []ui.Span
							if ci < len(tr.cells) {
								spans = buildTableCellSpans(ct, opts, d, tr.cells[ci], tr.header)
							} else {
								spans = []ui.Span{{Text: ""}}
							}
							ink := ct.BodyInk
							if tr.header {
								ink = ct.StrongInk
							}
							ui.Spans(spans).Style(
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
