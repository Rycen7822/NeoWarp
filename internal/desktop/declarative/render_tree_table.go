package declarative

import (
	"fmt"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	treeIndentStepPX      float32 = 16
	tableMinColumnWidthPX float32 = 96
	tableMaxColumnWidthPX float32 = 420
)

func renderTreeView(rc RenderContext) ui.Element {
	spec, ok := rc.Spec.(viewsv1.TreeSpec)
	if !ok {
		return renderMissingNotice(rc.Tokens, "Invalid Tree view payload")
	}

	t := kit.ResolveTokens(rc.Tokens)
	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius)

	root := ui.Column().Role(ui.RoleTree).Label("Declarative Tree View").Style(
		s.Width(s.Fill),
		s.Padding(pad),
		s.Gap(float32(r.ControlRadius)/2),
		s.Background(kit.Color(p.Raw.Background)),
	)
	root.Children(func() {
		if len(spec.Nodes) == 0 {
			ui.Text("No tree nodes").Style(
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextSub)),
				s.Padding(pad),
			)
			return
		}
		for _, node := range spec.Nodes {
			renderTreeNode(rc, t, node, 0)
		}
	})
	return root
}

func renderTreeNode(rc RenderContext, t kit.Tokens, node viewsv1.TreeNode, depth int) {
	p := t.Palette
	r := t.Ruler
	hasKids := len(node.Children) > 0 || node.Expandable
	expanded := node.Expanded
	if rc.Controller != nil {
		expanded = rc.Controller.IsTreeNodeExpanded(node.ID, node.Expanded)
	}

	indent := float32(depth)*treeIndentStepPX + float32(r.PanelRadius)
	rowH := float32(r.IconButtonSize) + float32(r.ControlRadius)
	glyph := float32(r.IconGlyphSize)

	row := ui.Row().
		Focusable().
		Role(ui.RoleTreeItem).
		Label("Tree node "+node.Label).
		Style(
			s.Width(s.Fill),
			s.MinHeight(rowH),
			s.Padding(float32(r.ControlRadius)/2, float32(r.PanelRadius), float32(r.ControlRadius)/2, indent),
			s.Align(s.Center),
			s.Gap(float32(r.ControlRadius)),
			s.Radius(float32(r.ControlRadius)),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.Surface2))),
		)

	nodeCopy := node
	row.OnClick(func() {
		if rc.Controller == nil {
			return
		}
		if hasKids {
			rc.Controller.ToggleTreeNode(nodeCopy.ID, nodeCopy.Expanded)
		}
		if nodeCopy.ActionID != "" && !rc.Frozen {
			rc.Controller.TriggerAction(nodeCopy.ActionID, map[string]string{
				"nodeId": nodeCopy.ID,
			})
		}
	})

	row.Children(func() {
		if hasKids {
			chev := icons.ChevronRight
			if expanded {
				chev = icons.ChevronDown
			}
			ui.Row().Style(
				s.Width(glyph),
				s.Height(glyph),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.TextColor(kit.Color(p.TextSub)),
				s.NoShrink(true),
			).Children(func() {
				icons.Render(chev, glyph)
			})
		} else {
			ui.Box().Style(s.Width(glyph), s.Height(glyph), s.NoShrink(true))
		}

		if node.Icon != "" {
			ui.Row().Style(
				s.Width(glyph),
				s.Height(glyph),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.TextColor(kit.Color(p.TextSub)),
				s.NoShrink(true),
			).Children(func() {
				icons.Render(node.Icon, glyph)
			})
		}

		ui.Text(node.Label).Style(
			kit.ApplyUIFont(t.UIFont),
			s.TextColor(kit.Color(p.TextMain)),
			s.SingleLine(true),
			s.Grow(1),
			s.MinWidth(0),
		)

		if node.Detail != "" {
			kit.TabularText(
				node.Detail,
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextSub)),
				s.NoShrink(true),
			)
		}
	})

	if expanded && len(node.Children) > 0 {
		for _, child := range node.Children {
			renderTreeNode(rc, t, child, depth+1)
		}
	}
}

func renderTableView(rc RenderContext) ui.Element {
	spec, ok := rc.Spec.(viewsv1.TableSpec)
	if !ok {
		return renderMissingNotice(rc.Tokens, "Invalid Table view payload")
	}

	t := kit.ResolveTokens(rc.Tokens)
	p := t.Palette
	r := t.Ruler
	page := ClampPagination(spec.Pagination, len(spec.Rows))
	visibleRows := ClampRows(spec.Rows, page)
	pad := float32(r.PanelRadius)

	root := ui.Column().Role(ui.RoleTable).Label("Declarative Table View").Style(
		s.Width(s.Fill),
		s.Padding(pad),
		s.Gap(pad),
		s.Background(kit.Color(p.Raw.Background)),
	)

	root.Children(func() {
		if len(spec.Columns) == 0 {
			ui.Text("No columns defined").Style(
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextSub)),
				s.Padding(pad),
			)
			return
		}

		// Table card container with header + clamped visible rows.
		card := ui.Column().Style(
			s.Width(s.Fill),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
			s.Radius(float32(r.ControlRadius)),
			s.Overflow(s.Clip),
		)
		card.Children(func() {
			renderTableHeaderRow(t, spec)
			if len(visibleRows) == 0 {
				ui.Row().Style(
					s.Width(s.Fill),
					s.Padding(pad, pad*2),
				).Children(func() {
					ui.Text("No rows on this page").Style(
						kit.ApplyUIFont(t.UIFont),
						s.TextColor(kit.Color(p.TextSub)),
					)
				})
			} else {
				for idx, row := range visibleRows {
					renderTableDataRow(rc, t, spec.Columns, row, idx)
				}
			}
		})

		renderTablePaginationBar(rc, t, page)
	})

	return root
}

func renderTableHeaderRow(t kit.Tokens, spec viewsv1.TableSpec) {
	p := t.Palette
	r := t.Ruler
	padV := float32(r.ControlRadius) + float32(r.PanelSeparatorWidth)*2
	padH := float32(r.PanelRadius)

	hdr := ui.Row().Role(ui.RoleRow).Label("Table Header Row").Style(
		s.Width(s.Fill),
		s.Padding(padV, padH),
		s.Gap(padH),
		s.Align(s.Center),
		s.Background(kit.Color(p.Surface2)),
		s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
		s.BorderColor(kit.Color(p.Outline)),
		s.NoShrink(true),
	)
	hdr.Children(func() {
		for _, col := range spec.Columns {
			label := col.Label
			if spec.SortBy != "" && spec.SortBy == col.ID {
				if spec.SortDesc {
					label += " \u2193"
				} else {
					label += " \u2191"
				}
			}
			cell := ui.Row().Role(ui.RoleColumnHeader).Style(tableColumnCellStyle(col))
			cell.Children(func() {
				ui.Text(label).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextMain)),
					s.SingleLine(true),
				)
			})
		}
	})
}

func renderTableDataRow(
	rc RenderContext,
	t kit.Tokens,
	cols []viewsv1.TableColumn,
	row viewsv1.TableRow,
	idx int,
) {
	p := t.Palette
	r := t.Ruler
	padV := float32(r.ControlRadius) + float32(r.PanelSeparatorWidth)
	padH := float32(r.PanelRadius)

	bg := p.Raw.Background
	if idx%2 == 1 {
		bg = p.Surface1
	}

	el := ui.Row().Role(ui.RoleRow).Label("Table Row "+row.ID).Style(
		s.Width(s.Fill),
		s.Padding(padV, padH),
		s.Gap(padH),
		s.Align(s.Center),
		s.Background(kit.Color(bg)),
		s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
		s.BorderColor(kit.Color(p.Outline)),
		s.Hover(s.Background(kit.Color(p.Surface2))),
	)
	if row.ActionID != "" && !rc.Frozen && rc.Controller != nil {
		rowCopy := row
		el.Focusable().Style(s.Cursor(s.CursorPointer)).OnClick(func() {
			rc.Controller.TriggerAction(rowCopy.ActionID, map[string]string{
				"rowId": rowCopy.ID,
			})
		})
	}

	el.Children(func() {
		for _, col := range cols {
			val := row.Cells[col.ID]
			cell := ui.Row().Role(ui.RoleCell).Style(tableColumnCellStyle(col))
			cell.Children(func() {
				if col.Numeric {
					kit.TabularText(
						val,
						kit.ApplyUIFont(t.UIFont),
						s.TextColor(kit.Color(p.TextMain)),
						s.SingleLine(true),
					)
				} else {
					ui.Text(val).Style(
						kit.ApplyUIFont(t.UIFont),
						s.TextColor(kit.Color(p.TextMain)),
						s.SingleLine(true),
					)
				}
			})
		}
	})
}

func tableColumnCellStyle(col viewsv1.TableColumn) s.Attr {
	justify := s.Start
	if col.Numeric {
		justify = s.End
	}
	if col.WidthPx > 0 {
		w := float32(col.WidthPx)
		if w < tableMinColumnWidthPX {
			w = tableMinColumnWidthPX
		}
		if w > tableMaxColumnWidthPX {
			w = tableMaxColumnWidthPX
		}
		return s.Of(
			s.Width(w),
			s.NoShrink(true),
			s.Align(s.Center),
			s.Justify(justify),
			s.Overflow(s.ClipX),
		)
	}
	return s.Of(
		s.Grow(1),
		s.MinWidth(tableMinColumnWidthPX),
		s.Align(s.Center),
		s.Justify(justify),
		s.Overflow(s.ClipX),
	)
}

func renderTablePaginationBar(rc RenderContext, t kit.Tokens, page ClampedPage) {
	p := t.Palette
	r := t.Ruler
	padH := float32(r.PanelRadius)

	bar := ui.Row().Label("Table Pagination").Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(padH),
		s.Padding(float32(r.ControlRadius), padH),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(p.Outline)),
		s.Radius(float32(r.ControlRadius)),
		s.NoShrink(true),
	)
	bar.Children(func() {
		kit.TabularText(
			FormatPageRange(page),
			kit.ApplyUIFont(t.UIFont),
			s.TextColor(kit.Color(p.TextSub)),
		)
		kit.Badge(kit.BadgeProps{
			Tokens:  t,
			Text:    fmt.Sprintf("Page %d/%d", page.PageIndex, page.PageCount),
			Tone:    kit.BadgeMuted,
			Tabular: true,
		})
		if page.Clamped {
			kit.Badge(kit.BadgeProps{
				Tokens: t,
				Text:   "Clamped",
				Tone:   kit.BadgeWarning,
			})
		}

		ui.Spacer()

		if prevReq, ok := PrevPageRequest(page); ok && !rc.Frozen && rc.Controller != nil {
			req := prevReq
			renderActionButton(t, "Prev", "Previous table page", false, func() {
				rc.Controller.RequestPage(req)
			})
		}
		if nextReq, ok := NextPageRequest(page); ok && !rc.Frozen && rc.Controller != nil {
			req := nextReq
			renderActionButton(t, "Next", "Next table page", false, func() {
				rc.Controller.RequestPage(req)
			})
		}
	})
}
