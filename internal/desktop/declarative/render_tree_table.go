package declarative

import (
	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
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
	t := kit.ResolveTokens(rc.Tokens)
	spec, ok := rc.Spec.(viewsv1.TreeSpec)
	if !ok {
		return renderMissingNotice(rc.Tokens, t.T(i18n.KeyDeclarativeInvalidTreeViewPayload))
	}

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
			ui.Text(t.T(i18n.KeyDeclarativeNoTreeNodes)).Style(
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
	glyph := kit.IconSizeControl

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
			s.Radius(kit.RadiusSM),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.Surface2))),
			kit.FocusRing(t),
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
			renderTreeGlyph(chev, glyph, p.TextSub)
		} else {
			ui.Box().Style(s.Width(glyph), s.Height(glyph), s.NoShrink(true))
		}

		if node.Icon != "" {
			renderTreeGlyph(node.Icon, glyph, p.TextSub)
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
				kit.MonoMicroAttrs(t, node.Detail),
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

func renderTreeGlyph(iconName string, glyph float32, color theme.RGBA) {
	ui.Row().Style(
		s.Width(glyph),
		s.Height(glyph),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.TextColor(kit.Color(color)),
		s.NoShrink(true),
	).Children(func() {
		icons.Render(iconName, glyph)
	})
}

func renderTableView(rc RenderContext) ui.Element {
	t := kit.ResolveTokens(rc.Tokens)
	spec, ok := rc.Spec.(viewsv1.TableSpec)
	if !ok {
		return renderMissingNotice(rc.Tokens, t.T(i18n.KeyDeclarativeInvalidTableViewPayload))
	}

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
			ui.Text(t.T(i18n.KeyDeclarativeNoColumnsDefined)).Style(
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextSub)),
				s.Padding(pad),
			)
			return
		}

		card := ui.Column().Style(
			s.Width(s.Fill),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
			s.Radius(kit.RadiusMD),
			s.Overflow(s.Clip),
		)
		card.Children(func() {
			renderTableHeaderRow(t, spec)
			if len(visibleRows) == 0 {
				ui.Row().Style(
					s.Width(s.Fill),
					s.Padding(pad, pad*2),
				).Children(func() {
					ui.Text(t.T(i18n.KeyDeclarativeNoRowsOnThisPage)).Style(
						kit.ApplyUIFont(t.UIFont),
						s.TextColor(kit.Color(p.TextSub)),
					)
				})
			} else {
				for _, row := range visibleRows {
					renderTableDataRow(rc, t, spec.Columns, row)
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
				kit.MicroLabel(t, label, s.SingleLine(true))
			})
		}
	})
}

func renderTableDataRow(
	rc RenderContext,
	t kit.Tokens,
	cols []viewsv1.TableColumn,
	row viewsv1.TableRow,
) {
	p := t.Palette
	r := t.Ruler
	padV := float32(r.ControlRadius) + float32(r.PanelSeparatorWidth)
	padH := float32(r.PanelRadius)

	el := ui.Row().Role(ui.RoleRow).Label("Table Row "+row.ID).Style(
		s.Width(s.Fill),
		s.Padding(padV, padH),
		s.Gap(padH),
		s.Align(s.Center),
		s.Background(kit.Color(p.Raw.Background)),
		s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
		s.BorderColor(kit.Color(p.Outline)),
		s.Hover(s.Background(kit.Color(p.Surface2))),
	)
	if row.ActionID != "" && !rc.Frozen && rc.Controller != nil {
		rowCopy := row
		el.Focusable().Style(s.Cursor(s.CursorPointer), kit.FocusRing(t)).OnClick(func() {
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
						kit.MonoMicroAttrs(t, val),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextMain)),
						s.SingleLine(true),
					)
				} else {
					ui.Text(val).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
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
	sizing := s.Of(s.Grow(1), s.MinWidth(tableMinColumnWidthPX))
	if col.WidthPx > 0 {
		w := min(max(float32(col.WidthPx), tableMinColumnWidthPX), tableMaxColumnWidthPX)
		sizing = s.Of(s.Width(w), s.NoShrink(true))
	}
	return s.Of(
		sizing,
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
		s.Padding(float32(r.ControlRadius), 2),
		s.NoShrink(true),
	)
	bar.Children(func() {
		rangeText := FormatPageRange(page)
		kit.TabularText(
			rangeText,
			kit.MonoMicroAttrs(t, rangeText),
			s.TextColor(kit.Color(p.TextSub)),
		)
		kit.Badge(kit.BadgeProps{
			Tokens:  t,
			Text:    t.Tf(i18n.KeyDeclarativePageDD, page.PageIndex, page.PageCount),
			Tone:    kit.BadgeMuted,
			Tabular: true,
		})
		if page.Clamped {
			kit.Badge(kit.BadgeProps{
				Tokens: t,
				Text:   t.T(i18n.KeyDeclarativeClamped),
				Tone:   kit.BadgeWarning,
			})
		}

		ui.Spacer()

		if prevReq, ok := PrevPageRequest(page); ok && !rc.Frozen && rc.Controller != nil {
			req := prevReq
			renderCompactActionButton(t, t.T(i18n.KeyDeclarativePrev), "Previous table page", func() {
				rc.Controller.RequestPage(req)
			})
		}
		if nextReq, ok := NextPageRequest(page); ok && !rc.Frozen && rc.Controller != nil {
			req := nextReq
			renderCompactActionButton(t, t.T(i18n.KeyDeclarativeNext), "Next table page", func() {
				rc.Controller.RequestPage(req)
			})
		}
	})
}
