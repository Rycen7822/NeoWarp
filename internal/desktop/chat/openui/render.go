package openui

import (
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative/chart"
	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/protocol/researchv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"
)

// RenderProps configures the zero-WebView native MyGo OpenUI renderer.
type RenderProps struct {
	Tokens   kit.Tokens
	Doc      *Document
	Runtime  *Runtime
	OnAction func(ActionEvent)
}

type reactiveDeps struct {
	vars          []string
	hasQueryOrMut bool
}

func (d reactiveDeps) empty() bool {
	return len(d.vars) == 0 && !d.hasQueryOrMut
}

type renderCtx struct {
	t        kit.Tokens
	mdOpts   *markdown.Options
	rt       *Runtime
	doc      *Document
	onAction func(ActionEvent)
}

// RenderDocument mounts an OpenUI Document natively onto MyGo primitives,
// mapping $state variables directly to reactive ui.Signals with fine-grained
// leaf and branch updates (zero full-tree rebuild on $state edits) and routing
// all actions exclusively through the injected OnAction callback.
func RenderDocument(props RenderProps) ui.Element {
	t := kit.ResolveTokensOrDefault(props.Tokens)
	p := t.Palette
	r := t.Ruler
	rt := props.Runtime
	if rt == nil {
		rt = NewRuntime(nil)
	}
	if props.Doc != nil {
		rt.bindDocumentQuiet(props.Doc)
	}

	mdOpts := &markdown.Options{
		Theme:              declarative.BuildMarkdownTheme(t),
		PreserveLineBreaks: true,
	}

	root := ui.Column().Role(ui.RoleRegion).Label("OpenUI native view").Style(
		s.Width(s.Fill),
		s.Gap(float32(r.PanelRadius)),
		s.TextColor(kit.Color(p.TextMain)),
	)

	root.Children(func() {
		ui.Watch(
			func() uint64 { return rt.DocRevision().Get() },
			func(_, _ uint64) { rt.runQueriesIfNeeded() },
		)
		ui.Dynamic(func() {
			_ = rt.DocRevision().Get()
			doc := rt.EvaluateCurrent()
			if doc == nil {
				return
			}
			rc := &renderCtx{
				t:        t,
				mdOpts:   mdOpts,
				rt:       rt,
				doc:      doc,
				onAction: props.OnAction,
			}
			rc.renderRoot()
		})
	})

	return root
}

func (rc *renderCtx) renderRoot() {
	if rc.doc == nil {
		return
	}
	if st, ok := rc.doc.Statements[rc.doc.EntryName]; ok && st != nil && st.Expr != nil {
		if !isDirectComponentExpr(rc.doc, st.Expr) {
			deps := collectReactiveDeps(rc.doc, st.Expr)
			if !deps.empty() {
				expr := st.Expr
				entry := rc.doc.EntryName
				ui.Dynamic(func() {
					rc.trackDeps(deps)
					val := rc.evalLive(expr, entry, nil)
					rc.renderDynamicValue(val, "")
				})
				return
			}
		}
	}
	if rc.doc.Root != nil {
		rc.renderNodeSafe(rc.doc.Root, "")
	}
}

func (rc *renderCtx) trackDeps(deps reactiveDeps) {
	for _, v := range deps.vars {
		_ = rc.rt.Signal(v).Get()
	}
	if deps.hasQueryOrMut {
		_ = rc.rt.QueryRevision().Get()
	}
}

func (rc *renderCtx) evalLive(expr Expr, stmtID string, locals map[string]any) any {
	if rc.doc == nil || expr == nil {
		return nil
	}
	ev := newEvalContext(rc.doc.Library, rc.doc.Statements, rc.doc.Order, rc.doc.Streaming, rc.rt)
	if len(locals) > 0 {
		ev.locals = cloneLocals(locals)
	}
	return ev.evalExpr(expr, stmtID, true)
}

func (rc *renderCtx) evalComponentLive(call *CallExpr, stmtID string, locals map[string]any) *ComponentNode {
	if rc.doc == nil || call == nil {
		return nil
	}
	ev := newEvalContext(rc.doc.Library, rc.doc.Statements, rc.doc.Order, rc.doc.Streaming, rc.rt)
	if len(locals) > 0 {
		ev.locals = cloneLocals(locals)
	}
	if cn, ok := ev.evalComponentCall(call, stmtID, true).(*ComponentNode); ok {
		return cn
	}
	return nil
}

func (rc *renderCtx) propExpr(node *ComponentNode, propName string) Expr {
	if node == nil || node.rawExpr == nil || rc.doc == nil || rc.doc.Library == nil {
		return nil
	}
	spec, ok := rc.doc.Library.LookupComponent(node.Type)
	if !ok {
		return nil
	}
	for i, ps := range spec.Props {
		if ps.Name == propName {
			if i < len(node.rawExpr.Args) {
				return node.rawExpr.Args[i]
			}
			return nil
		}
	}
	return nil
}

func (rc *renderCtx) reactiveText(node *ComponentNode, propName, fallback string, style ...s.Attr) {
	if ex := rc.propExpr(node, propName); ex != nil {
		if deps := collectReactiveDeps(rc.doc, ex); !deps.empty() {
			stmtID := node.StatementID
			locals := node.locals
			ui.Text(func() string {
				rc.trackDeps(deps)
				val := rc.evalLive(ex, stmtID, locals)
				if val == nil || val == omitted {
					return ""
				}
				return toStringJS(val)
			}).Style(style...)
			return
		}
	}
	ui.Text(fallback).Style(style...)
}

func (rc *renderCtx) reactiveTabularText(node *ComponentNode, propName, fallback string, style ...s.Attr) {
	if ex := rc.propExpr(node, propName); ex != nil {
		if deps := collectReactiveDeps(rc.doc, ex); !deps.empty() {
			stmtID := node.StatementID
			locals := node.locals
			kit.TabularText(func() string {
				rc.trackDeps(deps)
				val := rc.evalLive(ex, stmtID, locals)
				if val == nil || val == omitted {
					return ""
				}
				return toStringJS(val)
			}, style...)
			return
		}
	}
	kit.TabularText(fallback, style...)
}

func (rc *renderCtx) renderNodeSafe(node *ComponentNode, formName string) {
	if node == nil {
		return
	}
	defer func() {
		if rec := recover(); rec != nil {
			renderErrorBadge(rc.t, fmt.Sprintf("Render error in %s: %v", node.Type, rec))
		}
	}()
	rc.renderNode(node, formName)
}

func (rc *renderCtx) renderNode(node *ComponentNode, formName string) {
	t := rc.t
	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius)

	switch node.Type {
	case "Stack", "Column", "Row", "Buttons":
		dir := s.Vertical
		if node.Type == "Row" || node.Type == "Buttons" || propString(node, "direction") == "row" {
			dir = s.Horizontal
		}
		gap := propFloat32(node, "gap", pad)
		attrs := []s.Attr{s.Direction(dir), s.Gap(gap), s.Width(s.Fill)}
		if dir == s.Horizontal {
			attrs = append(attrs, s.Wrap(true), s.Align(s.Center))
		}
		ui.Box().Style(attrs...).Children(func() {
			rc.renderChildrenProp(node, "children", formName)
		})

	case "Grid":
		rc.renderGridNode(node, formName)

	case "Card":
		ui.Column().Role(ui.RoleGroup).Label("Card "+propString(node, "title")).Style(
			s.Width(s.Fill),
			s.Padding(pad),
			s.Gap(pad),
			s.Radius(pad),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			titleEx := rc.propExpr(node, "title")
			titleVal := propString(node, "title")
			if titleVal != "" || (titleEx != nil && !collectReactiveDeps(rc.doc, titleEx).empty()) {
				rc.reactiveText(
					node,
					"title",
					titleVal,
					kit.ApplyUIFont(t.UIFont),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextMain)),
				)
			}
			subEx := rc.propExpr(node, "subtitle")
			subVal := propString(node, "subtitle")
			if subVal != "" || (subEx != nil && !collectReactiveDeps(rc.doc, subEx).empty()) {
				rc.reactiveText(
					node,
					"subtitle",
					subVal,
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
				)
			}
			rc.renderChildrenProp(node, "children", formName)
		})

	case "Header":
		ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
			rc.reactiveText(
				node,
				"title",
				propString(node, "title"),
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(t.UIFont.Size+3),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextMain)),
			)
			subEx := rc.propExpr(node, "subtitle")
			subVal := propString(node, "subtitle")
			if subVal != "" || (subEx != nil && !collectReactiveDeps(rc.doc, subEx).empty()) {
				rc.reactiveText(
					node,
					"subtitle",
					subVal,
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
				)
			}
		})

	case "Tabs":
		rc.renderTabsNode(node, formName)

	case "Collapsible":
		rc.renderCollapsibleNode(node, formName)

	case "Text", "TextContent":
		variant := propString(node, "variant")
		attrs := []s.Attr{kit.ApplyUIFont(t.UIFont), s.TextColor(kit.Color(p.TextMain))}
		switch variant {
		case "heading":
			attrs = append(attrs, s.FontSize(t.UIFont.Size+2), s.FontWeight(s.Semibold))
		case "muted":
			attrs = append(attrs, s.TextColor(kit.Color(p.TextSub)))
		case "code":
			attrs = []s.Attr{kit.ApplyTerminalFont(t.TerminalFont), s.TextColor(kit.Color(p.TextMain))}
		}
		rc.reactiveText(node, "text", propString(node, "text"), attrs...)

	case "Heading":
		lvl := int(propFloat32(node, "level", 2))
		delta := float32(max(4-lvl, 1))
		rc.reactiveText(
			node,
			"text",
			propString(node, "text"),
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(t.UIFont.Size+delta),
			s.FontWeight(s.Semibold),
			s.TextColor(kit.Color(p.TextMain)),
		)

	case "Stat", "KPI", "Metric":
		ui.Column().Role(ui.RoleGroup).Style(
			s.Padding(pad),
			s.Gap(2),
			s.Radius(float32(r.ControlRadius)),
			s.Background(kit.Color(p.Surface2)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			rc.reactiveText(
				node,
				"label",
				propString(node, "label"),
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
			)
			rc.reactiveTabularText(
				node,
				"value",
				toStringJS(node.Props["value"]),
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(t.UIFont.Size+4),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextMain)),
			)
			deltaEx := rc.propExpr(node, "delta")
			deltaVal := propString(node, "delta")
			if deltaVal != "" || (deltaEx != nil && !collectReactiveDeps(rc.doc, deltaEx).empty()) {
				rc.reactiveText(
					node,
					"delta",
					deltaVal,
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.StatusGreen)),
				)
			}
		})

	case "Form":
		name := propString(node, "name")
		ui.Column().Role(ui.RoleGroup).Label("Form "+name).Style(s.Width(s.Fill), s.Gap(pad)).Children(func() {
			rc.renderChildrenProp(node, "children", name)
		})

	case "FormControl":
		ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
			rc.reactiveText(
				node,
				"label",
				propString(node, "label"),
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.FontWeight(s.Medium),
				s.TextColor(kit.Color(p.TextSub)),
			)
			rc.renderChildrenProp(node, "child", formName)
		})

	case "Input", "TextArea":
		rc.renderInputNode(node, formName, node.Type == "TextArea")

	case "Select":
		rc.renderSelectNode(node, formName)

	case "Checkbox", "Toggle":
		rc.renderBoolControlNode(node, formName, node.Type == "Toggle")

	case "Button":
		rc.renderButtonNode(node, formName)

	default:
		rc.renderReactiveLeaf(node, formName)
	}
}

func (rc *renderCtx) renderReactiveLeaf(node *ComponentNode, formName string) {
	if node.rawExpr != nil {
		if deps := collectReactiveDeps(rc.doc, node.rawExpr); !deps.empty() {
			call := node.rawExpr
			stmtID := node.StatementID
			locals := node.locals
			ui.Dynamic(func() {
				rc.trackDeps(deps)
				if fresh := rc.evalComponentLive(call, stmtID, locals); fresh != nil {
					rc.renderLeafStatic(fresh, formName)
				}
			})
			return
		}
	}
	rc.renderLeafStatic(node, formName)
}

func (rc *renderCtx) renderLeafStatic(node *ComponentNode, formName string) {
	if node == nil {
		return
	}
	defer func() {
		if rec := recover(); rec != nil {
			renderErrorBadge(rc.t, fmt.Sprintf("Render error in %s: %v", node.Type, rec))
		}
	}()
	t := rc.t
	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius)

	switch node.Type {
	case "Divider":
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(pad)).Children(func() {
			ui.Box().Style(s.Grow(1), s.Height(1), s.Background(kit.Color(p.Outline)))
			if lbl := propString(node, "label"); lbl != "" {
				ui.Text(lbl).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
				)
				ui.Box().Style(s.Grow(1), s.Height(1), s.Background(kit.Color(p.Outline)))
			}
		})

	case "Markdown":
		content := propString(node, "content")
		if content != "" {
			markdown.View(content, rc.mdOpts).Style(s.Width(s.Fill))
		}

	case "Badge", "Tag":
		toneStr := propString(node, "tone")
		if toneStr == "" {
			toneStr = propString(node, "color")
		}
		kit.Badge(kit.BadgeProps{
			Tokens: t,
			Text:   propString(node, "text"),
			Tone:   mapBadgeTone(toneStr),
		})

	case "Alert":
		border := p.Raw.Accent
		switch propString(node, "tone") {
		case "success":
			border = p.StatusGreen
		case "warning":
			border = p.StatusWarning
		case "error":
			border = p.StatusError
		}
		ui.Column().Role(ui.RoleStatus).Style(
			s.Width(s.Fill),
			s.Padding(pad),
			s.Gap(4),
			s.Radius(float32(r.ControlRadius)),
			s.Background(kit.Color(p.Surface2)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(border)),
		).Children(func() {
			ui.Text(propString(node, "title")).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextMain)),
			)
			if msg := propString(node, "message"); msg != "" {
				ui.Text(msg).Style(kit.ApplyUIFont(t.UIFont), s.TextColor(kit.Color(p.TextSub)))
			}
		})

	case "Table":
		renderTableNode(t, node)

	case "List":
		rc.renderListNode(node, formName)

	case "Code":
		ui.Column().Style(
			s.Width(s.Fill),
			s.Padding(pad),
			s.Radius(float32(r.ControlRadius)),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			ui.Text(propString(node, "code")).Style(
				kit.ApplyTerminalFont(t.TerminalFont),
				s.TextColor(kit.Color(p.TextMain)),
			)
		})

	case "Diff":
		renderDiffNode(t, node)

	case "Chart", "BarChart", "LineChart":
		rc.renderChartNode(node)
	}
}

func (rc *renderCtx) renderChildrenProp(node *ComponentNode, propName, formName string) {
	chExpr := rc.propExpr(node, propName)
	if chExpr == nil {
		rc.renderDynamicValue(node.Props[propName], formName)
		return
	}
	unwrapped := unwrapRefToArray(rc.doc, chExpr)
	if arr, ok := unwrapped.(*ArrayExpr); ok {
		for _, elExpr := range arr.Elements {
			rc.renderChildExpr(elExpr, node.StatementID, formName, node.locals)
		}
		return
	}
	if isDirectComponentExpr(rc.doc, chExpr) {
		rc.renderDynamicValue(node.Props[propName], formName)
		return
	}
	deps := collectReactiveDeps(rc.doc, chExpr)
	if !deps.empty() {
		expr := chExpr
		stmtID := node.StatementID
		locals := node.locals
		ui.Dynamic(func() {
			rc.trackDeps(deps)
			rc.renderDynamicValue(rc.evalLive(expr, stmtID, locals), formName)
		})
		return
	}
	rc.renderDynamicValue(node.Props[propName], formName)
}

func (rc *renderCtx) renderChildExpr(elExpr Expr, parentStmtID, formName string, locals map[string]any) {
	if isDirectComponentExpr(rc.doc, elExpr) {
		val := rc.evalLive(elExpr, parentStmtID, locals)
		rc.renderDynamicValue(val, formName)
		return
	}
	deps := collectReactiveDeps(rc.doc, elExpr)
	if !deps.empty() {
		expr := elExpr
		ui.Dynamic(func() {
			rc.trackDeps(deps)
			val := rc.evalLive(expr, parentStmtID, locals)
			rc.renderDynamicValue(val, formName)
		})
		return
	}
	val := rc.evalLive(elExpr, parentStmtID, locals)
	rc.renderDynamicValue(val, formName)
}

func (rc *renderCtx) renderDynamicValue(val any, formName string) {
	switch x := val.(type) {
	case *ComponentNode:
		rc.renderNodeSafe(x, formName)
	case []any:
		for _, el := range x {
			if cn, ok := el.(*ComponentNode); ok {
				rc.renderNodeSafe(cn, formName)
			}
		}
	}
}

func (rc *renderCtx) renderGridNode(node *ComponentNode, formName string) {
	cols := max(int(propFloat32(node, "columns", 2)), 1)
	gap := propFloat32(node, "gap", float32(rc.t.Ruler.PanelRadius))
	chExpr := unwrapRefToArray(rc.doc, rc.propExpr(node, "children"))
	if arr, ok := chExpr.(*ArrayExpr); ok {
		ui.Column().Style(s.Width(s.Fill), s.Gap(gap)).Children(func() {
			for i := 0; i < len(arr.Elements); i += cols {
				end := min(i+cols, len(arr.Elements))
				ui.Row().Style(s.Width(s.Fill), s.Gap(gap)).Children(func() {
					for _, el := range arr.Elements[i:end] {
						cellExpr := el
						ui.Box().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
							rc.renderChildExpr(cellExpr, node.StatementID, formName, node.locals)
						})
					}
				})
			}
		})
		return
	}
	children := toNodeSlice(node.Props["children"])
	ui.Column().Style(s.Width(s.Fill), s.Gap(gap)).Children(func() {
		for i := 0; i < len(children); i += cols {
			end := min(i+cols, len(children))
			ui.Row().Style(s.Width(s.Fill), s.Gap(gap)).Children(func() {
				for _, child := range children[i:end] {
					cNode := child
					ui.Box().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
						rc.renderNodeSafe(cNode, formName)
					})
				}
			})
		}
	})
}

func (rc *renderCtx) renderCollapsibleNode(node *ComponentNode, formName string) {
	t := rc.t
	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius)
	openSig := ui.NewSignal(toBool(resolveBoundVal(rc.rt, node.Props["open"])))
	if br, ok := node.Props["open"].(BindingRef); ok {
		stateSig := rc.rt.Signal(br.Var)
		ui.Watch(
			func() bool { return toBool(stateSig.Get()) },
			func(v, _ bool) {
				if openSig.Peek() != v {
					openSig.Set(v)
				}
			},
		)
	}
	co := ui.CollapsibleBase(openSig)
	co.Trigger.Label(propString(node, "title")).Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(6),
		s.Padding(6, pad),
		s.Radius(float32(r.ControlRadius)),
		s.Background(kit.Color(p.Surface2)),
		s.Cursor(s.CursorPointer),
	).OnClick(func() {
		next := !openSig.Peek()
		openSig.Set(next)
		if br, ok := node.Props["open"].(BindingRef); ok {
			rc.rt.SetState(br.Var, next)
		}
	}).Children(func() {
		ui.Show(openSig, func() { icons.Render(icons.ChevronDown, 12) }, func() { icons.Render(icons.ChevronRight, 12) })
		rc.reactiveText(
			node,
			"title",
			propString(node, "title"),
			kit.ApplyUIFont(t.UIFont),
			s.FontWeight(s.Medium),
			s.TextColor(kit.Color(p.TextMain)),
		)
	})
	co.Panel(func(panel ui.Element) {
		panel.Style(s.Width(s.Fill), s.Padding(6, 0, 0, 12), s.Gap(6))
		rc.renderChildrenProp(node, "children", formName)
	})
}

func (rc *renderCtx) renderTabsNode(node *ComponentNode, formName string) {
	t := rc.t
	p := t.Palette
	r := t.Ruler
	items := toNodeSlice(node.Props["items"])
	if len(items) == 0 {
		return
	}
	initVal := concatStringJS(resolveBoundVal(rc.rt, node.Props["value"]))
	if initVal == "" {
		initVal = propString(items[0], "value")
	}
	active := ui.NewSignal(initVal)
	if br, ok := node.Props["value"].(BindingRef); ok {
		stateSig := rc.rt.Signal(br.Var)
		ui.Watch(
			func() string {
				v := concatStringJS(stateSig.Get())
				if v == "" {
					return propString(items[0], "value")
				}
				return v
			},
			func(v, _ string) {
				if active.Peek() != v {
					active.Set(v)
				}
			},
		)
	}
	ui.Column().Style(s.Width(s.Fill), s.Gap(float32(r.PanelRadius))).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
			for _, it := range items {
				val := propString(it, "value")
				lbl := propString(it, "label")
				btn := ui.Row().Role(ui.RoleButton).Label("Tab "+lbl).Focusable().Style(
					s.Padding(4, 10),
					s.Radius(float32(r.ControlRadius)),
					s.Cursor(s.CursorPointer),
					s.Dynamic(func() s.Attr {
						if active.Get() == val {
							return s.Of(s.Background(kit.Color(p.Raw.Accent)), s.TextColor(kit.Color(p.AccentText)))
						}
						return s.Of(s.Background(kit.Color(p.Surface2)), s.TextColor(kit.Color(p.TextMain)))
					}),
				)
				btn.OnClick(func() {
					active.Set(val)
					if br, ok := node.Props["value"].(BindingRef); ok {
						rc.rt.SetState(br.Var, val)
					}
				})
				btn.Children(func() {
					ui.Text(lbl).Style(kit.ApplyUIFont(t.UIFont), s.FontSize(kit.CompactFontSize(t.UIFont)))
				})
			}
		})
		ui.Dynamic(func() {
			cur := active.Get()
			for _, it := range items {
				if propString(it, "value") == cur {
					rc.renderChildrenProp(it, "children", formName)
					break
				}
			}
		})
	})
}

func renderTableNode(t kit.Tokens, node *ComponentNode) {
	p := t.Palette
	r := t.Ruler
	cols := toNodeSlice(node.Props["columns"])
	if len(cols) == 0 {
		return
	}
	rowCount := 0
	colData := make([][]any, len(cols))
	for i, c := range cols {
		if arr, ok := c.Props["data"].([]any); ok {
			colData[i] = arr
			if len(arr) > rowCount {
				rowCount = len(arr)
			}
		}
	}
	ui.Column().Role(ui.RoleTable).Label("OpenUI table").Style(
		s.Width(s.Fill),
		s.Radius(float32(r.ControlRadius)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(p.Outline)),
		s.Overflow(s.Clip),
	).Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(6, 8),
			s.Gap(8),
			s.Background(kit.Color(p.Surface2)),
		).Children(func() {
			for _, c := range cols {
				ui.Text(propString(c, "label")).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextMain)),
					s.Grow(1),
					s.MinWidth(0),
				)
			}
		})
		for ri := 0; ri < rowCount; ri++ {
			bg := p.Raw.Background
			if ri%2 == 1 {
				bg = p.Surface1
			}
			ui.Row().Style(
				s.Width(s.Fill),
				s.Padding(5, 8),
				s.Gap(8),
				s.Background(kit.Color(bg)),
			).Children(func() {
				for ci := range cols {
					cell := ""
					if ri < len(colData[ci]) && colData[ci][ri] != nil {
						cell = toStringJS(colData[ci][ri])
					}
					ui.Text(cell).Style(
						kit.ApplyUIFont(t.UIFont),
						s.TextColor(kit.Color(p.TextMain)),
						s.Grow(1),
						s.MinWidth(0),
					)
				}
			})
		}
	})
}

func (rc *renderCtx) renderListNode(node *ComponentNode, formName string) {
	arr, ok := node.Props["items"].([]any)
	if !ok {
		return
	}
	t := rc.t
	p := t.Palette
	ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
		for _, item := range arr {
			if cn, ok := item.(*ComponentNode); ok {
				rc.renderNodeSafe(cn, formName)
				continue
			}
			if item != nil {
				ui.Text("\u2022 "+toStringJS(item)).Style(
					kit.ApplyUIFont(t.UIFont),
					s.TextColor(kit.Color(p.TextMain)),
				)
			}
		}
	})
}

func renderDiffNode(t kit.Tokens, node *ComponentNode) {
	p := t.Palette
	r := t.Ruler
	path := propString(node, "path")
	patch := propString(node, "patch")
	box := ui.Box().Label("OpenUI diff "+path).Style(
		s.Width(s.Fill),
		s.MaxHeight(360),
		s.Overflow(s.Scroll),
		s.Radius(float32(r.ControlRadius)),
		s.Background(kit.Color(p.Raw.Background)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(p.Outline)),
	)
	box.Children(func() {
		if files, err := editor.ParsePatch(patch); err == nil && len(files) > 0 {
			norm := kit.NormalizeTerminalFont(t.TerminalFont)
			ds := &editor.DiffState{
				Layout:     editor.DiffUnified,
				Editable:   false,
				FitContent: true,
				Font:       editor.Font{Family: norm.Family, Size: norm.Size},
				LineHeight: norm.LineHeight,
				Theme:      declarative.BuildDiffEditorTheme(t),
			}
			ds.SetPatch(files[0])
			editor.DiffView(ds).Style(s.Width(s.Fill))
			return
		}
		ui.Text(patch).Style(kit.ApplyTerminalFont(t.TerminalFont), s.TextColor(kit.Color(p.TextMain)), s.Padding(8))
	})
}

func (rc *renderCtx) renderChartNode(node *ComponentNode) {
	t := rc.t
	title := propString(node, "title")
	if title == "" {
		title = node.Type
	}
	kind := researchv1.SeriesBar
	if node.Type == "LineChart" || propString(node, "type") == "line" {
		kind = researchv1.SeriesLine
	} else if propString(node, "type") == "scatter" {
		kind = researchv1.SeriesScatter
	}
	labels, _ := node.Props["labels"].([]any)
	rawSeries, _ := node.Props["series"].([]any)

	var series []researchv1.ChartSeries
	for si, rs := range rawSeries {
		sName := fmt.Sprintf("Series %d", si+1)
		var vals []any
		switch x := rs.(type) {
		case *ComponentNode:
			if n := propString(x, "name"); n != "" {
				sName = n
			}
			vals, _ = x.Props["values"].([]any)
		case map[string]any:
			if n, ok := x["name"].(string); ok && n != "" {
				sName = n
			}
			vals, _ = x["values"].([]any)
		}
		pts := make([]researchv1.ChartPoint, 0, len(vals))
		for vi, v := range vals {
			y := toNumber(v)
			lbl := ""
			if vi < len(labels) {
				lbl = toStringJS(labels[vi])
			}
			pts = append(pts, researchv1.ChartPoint{X: float64(vi), Y: &y, Label: lbl})
		}
		if len(pts) > 0 {
			series = append(series, researchv1.ChartSeries{
				ID:     fmt.Sprintf("s%d", si+1),
				Label:  sName,
				Kind:   kind,
				Points: pts,
			})
		}
	}

	if len(series) == 0 {
		ui.Text(title).Style(kit.ApplyUIFont(t.UIFont), s.TextColor(kit.Color(t.Palette.TextSub)))
		return
	}
	spec := researchv1.ChartSpec{
		Version:       researchv1.Version1,
		SchemaVersion: researchv1.SchemaVersion,
		ID:            "openui-" + node.StatementID,
		Title:         title,
		XAxis:         researchv1.AxisSpec{Label: "X", Scale: researchv1.AxisLinear},
		YAxis:         researchv1.AxisSpec{Label: "Y", Scale: researchv1.AxisLinear},
		Series:        series,
	}
	cs := chart.NewChartState(t)
	errSig := ui.NewSignal("")
	ui.Watch(
		func() uint64 { return rc.rt.DocRevision().Get() },
		func(_, _ uint64) {
			if err := cs.SetSpec(spec, chart.LayoutOptions{}); err != nil {
				errSig.Set(err.Error())
			} else if errSig.Peek() != "" {
				errSig.Set("")
			}
		},
	)
	ui.Show(
		func() bool { return errSig.Get() != "" },
		func() { renderErrorBadge(t, errSig.Peek()) },
		func() { chart.View(chart.Props{State: cs, Label: "OpenUI chart " + title}) },
	)
}

func (rc *renderCtx) renderInputNode(node *ComponentNode, formName string, multi bool) {
	t := rc.t
	p := t.Palette
	r := t.Ruler
	name := propString(node, "name")
	placeholder := propString(node, "placeholder")
	compType := "input"
	if multi {
		compType = "textarea"
	}
	initVal := concatStringJS(resolveBoundVal(rc.rt, node.Props["value"]))
	valSig := ui.NewSignal(initVal)
	errSig := ui.NewSignal("")
	rules, _ := node.Props["rules"].(map[string]any)

	if br, ok := node.Props["value"].(BindingRef); ok {
		stateSig := rc.rt.Signal(br.Var)
		ui.Watch(
			func() string { return concatStringJS(stateSig.Get()) },
			func(v, _ string) {
				if valSig.Peek() != v {
					valSig.Set(v)
				}
			},
		)
	}

	onEdit := func() {
		v := valSig.Peek()
		if ok, msg := ValidateField(rules, v); !ok {
			errSig.Set(msg)
		} else {
			errSig.Set("")
		}
		rc.rt.SetFormField(formName, name, v, compType)
		if br, ok := node.Props["value"].(BindingRef); ok {
			rc.rt.SetState(br.Var, v)
		}
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
		styleAttrs := []s.Attr{
			kit.ApplyUIFont(t.UIFont),
			s.Width(s.Fill),
			s.Padding(5, 8),
			s.Radius(float32(r.ControlRadius)),
			s.Background(kit.Color(p.Raw.Background)),
			s.TextColor(kit.Color(p.TextMain)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
		}
		if multi {
			ta := ui.TextArea(valSig).Lines(2, 6).Placeholder(placeholder)
			ta.Label(name).OnChange(onEdit)
			ta.Style(styleAttrs...)
		} else {
			in := ui.TextInput(valSig).Placeholder(placeholder)
			in.Label(name).OnChange(onEdit)
			in.Style(styleAttrs...)
		}
		ui.Show(func() bool { return errSig.Get() != "" }, func() {
			ui.Text(errSig.Get).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.StatusError)),
			)
		})
	})
}

func (rc *renderCtx) renderSelectNode(node *ComponentNode, formName string) {
	t := rc.t
	p := t.Palette
	r := t.Ruler
	name := propString(node, "name")
	items := toNodeSlice(node.Props["items"])
	curSig := ui.NewSignal(concatStringJS(resolveBoundVal(rc.rt, node.Props["value"])))

	if br, ok := node.Props["value"].(BindingRef); ok {
		stateSig := rc.rt.Signal(br.Var)
		ui.Watch(
			func() string { return concatStringJS(stateSig.Get()) },
			func(v, _ string) {
				if curSig.Peek() != v {
					curSig.Set(v)
				}
			},
		)
	}

	ui.Row().Role(ui.RoleGroup).Label("Select "+name).Style(s.Width(s.Fill), s.Wrap(true), s.Gap(4)).Children(func() {
		for _, it := range items {
			val := propString(it, "value")
			lbl := propString(it, "label")
			btn := ui.Row().Role(ui.RoleButton).Label(lbl).Focusable().Style(
				s.Padding(4, 10),
				s.Radius(float32(r.ControlRadius)),
				s.Cursor(s.CursorPointer),
				s.Dynamic(func() s.Attr {
					if curSig.Get() == val {
						return s.Of(s.Background(kit.Color(p.Raw.Accent)), s.TextColor(kit.Color(p.AccentText)))
					}
					return s.Of(s.Background(kit.Color(p.Surface2)), s.TextColor(kit.Color(p.TextMain)))
				}),
			)
			btn.OnClick(func() {
				curSig.Set(val)
				rc.rt.SetFormField(formName, name, val, "select")
				if br, ok := node.Props["value"].(BindingRef); ok {
					rc.rt.SetState(br.Var, val)
				}
			})
			btn.Children(func() {
				ui.Text(lbl).Style(kit.ApplyUIFont(t.UIFont), s.FontSize(kit.CompactFontSize(t.UIFont)))
			})
		}
	})
}

func (rc *renderCtx) renderBoolControlNode(node *ComponentNode, formName string, isToggle bool) {
	name := propString(node, "name")
	label := propString(node, "label")
	if label == "" {
		label = name
	}
	checkedSig := ui.NewSignal(toBool(resolveBoundVal(rc.rt, node.Props["checked"])))
	if br, ok := node.Props["checked"].(BindingRef); ok {
		stateSig := rc.rt.Signal(br.Var)
		ui.Watch(
			func() bool { return toBool(stateSig.Get()) },
			func(v, _ bool) {
				if checkedSig.Peek() != v {
					checkedSig.Set(v)
				}
			},
		)
	}
	onToggle := func() {
		v := checkedSig.Peek()
		comp := "checkbox"
		if isToggle {
			comp = "toggle"
		}
		rc.rt.SetFormField(formName, name, v, comp)
		if br, ok := node.Props["checked"].(BindingRef); ok {
			rc.rt.SetState(br.Var, v)
		}
	}
	if isToggle {
		ui.Toggle(checkedSig, label).OnChange(onToggle)
	} else {
		ui.Checkbox(checkedSig, label).OnChange(onToggle)
	}
}

func (rc *renderCtx) renderButtonNode(node *ComponentNode, formName string) {
	t := rc.t
	p := t.Palette
	r := t.Ruler
	label := propString(node, "label")
	variant := propString(node, "variant")
	bg := p.Surface2
	fg := p.TextMain
	border := p.Outline
	switch variant {
	case "primary":
		bg = p.Raw.Accent
		fg = p.AccentText
		border = p.Raw.Accent
	case "danger":
		fg = p.StatusError
		border = p.StatusError
	}
	btn := ui.Row().Role(ui.RoleButton).Label(label).Focusable().Style(
		s.Align(s.Center),
		s.Padding(5, 12),
		s.Radius(float32(r.ControlRadius)),
		s.Background(kit.Color(bg)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(border)),
		s.Cursor(s.CursorPointer),
	)
	btn.OnClick(func() {
		if plan, ok := node.Props["action"].(*ActionPlan); ok {
			rc.rt.DispatchAction(plan, formName, rc.onAction)
			return
		}
		if plan, ok := node.Props["share"].(*ActionPlan); ok {
			rc.rt.DispatchAction(plan, formName, rc.onAction)
			return
		}
		liveLabel := label
		if ex := rc.propExpr(node, "label"); ex != nil {
			if v := rc.evalLive(ex, node.StatementID, node.locals); v != nil && v != omitted {
				liveLabel = toStringJS(v)
			}
		}
		rc.rt.DispatchAction(&ActionPlan{
			Actions: []ActionStep{{Action: "ToAssistant", Args: []any{liveLabel}}},
		}, formName, rc.onAction)
	})
	btn.Children(func() {
		rc.reactiveText(
			node,
			"label",
			label,
			kit.ApplyUIFont(t.UIFont),
			s.FontWeight(s.Medium),
			s.TextColor(kit.Color(fg)),
			s.NoWrap(true),
		)
	})
}

func isDirectComponentExpr(doc *Document, expr Expr) bool {
	switch x := expr.(type) {
	case *CallExpr:
		return !x.IsFunc && x.Name != "Action" && x.Name != "Query" && x.Name != "Mutation"
	case *RefExpr:
		if doc == nil || strings.HasPrefix(x.Name, "$") {
			return false
		}
		st, ok := doc.Statements[x.Name]
		if !ok || st == nil || st.Kind != StmtValue {
			return false
		}
		call, ok := st.Expr.(*CallExpr)
		return ok && !call.IsFunc && call.Name != "Action" && call.Name != "Query" && call.Name != "Mutation"
	}
	return false
}

func unwrapRefToArray(doc *Document, expr Expr) Expr {
	if ref, ok := expr.(*RefExpr); ok && doc != nil && !strings.HasPrefix(ref.Name, "$") {
		if st, ok := doc.Statements[ref.Name]; ok && st != nil && st.Kind == StmtValue {
			if arr, ok := st.Expr.(*ArrayExpr); ok {
				return arr
			}
		}
	}
	return expr
}

func collectReactiveDeps(doc *Document, expr Expr) reactiveDeps {
	if expr == nil {
		return reactiveDeps{}
	}
	varSet := make(map[string]bool)
	visited := make(map[string]bool)
	hasQM := false

	var walk func(e Expr, depth int)
	walk = func(e Expr, depth int) {
		if e == nil || depth >= maxParseDepth {
			return
		}
		depth++
		switch x := e.(type) {
		case *RefExpr:
			if strings.HasPrefix(x.Name, "$") {
				varSet[x.Name] = true
				return
			}
			if doc == nil {
				return
			}
			if doc.Queries[x.Name] != nil || doc.Mutations[x.Name] != nil {
				hasQM = true
				return
			}
			if visited[x.Name] {
				return
			}
			visited[x.Name] = true
			if st, ok := doc.Statements[x.Name]; ok && st != nil {
				walk(st.Expr, depth)
			}
		case *BindAssignExpr:
			walk(x.Value, depth)
		case *ArrayExpr:
			for _, el := range x.Elements {
				walk(el, depth)
			}
		case *ObjectExpr:
			for _, ent := range x.Entries {
				walk(ent.Value, depth)
			}
		case *UnaryExpr:
			walk(x.Operand, depth)
		case *BinaryExpr:
			walk(x.Left, depth)
			walk(x.Right, depth)
		case *TernaryExpr:
			walk(x.Cond, depth)
			walk(x.Then, depth)
			walk(x.Else, depth)
		case *MemberExpr:
			walk(x.Target, depth)
		case *IndexExpr:
			walk(x.Target, depth)
			walk(x.Index, depth)
		case *CallExpr:
			if x.Name == "Action" {
				return
			}
			if x.IsFunc {
				if isBuiltinAction(x.Name) {
					return
				}
				if doc != nil && doc.Library != nil {
					if _, isAct := doc.Library.LookupAction(x.Name); isAct {
						return
					}
				}
			}
			for _, a := range x.Args {
				walk(a, depth)
			}
		}
	}
	walk(expr, 0)

	vars := make([]string, 0, len(varSet))
	for v := range varSet {
		vars = append(vars, v)
	}
	sortStringsASCII(vars)
	return reactiveDeps{vars: vars, hasQueryOrMut: hasQM}
}

func renderErrorBadge(t kit.Tokens, msg string) {
	kit.Badge(kit.BadgeProps{Tokens: t, Text: msg, Tone: kit.BadgeError})
}

func resolveBoundVal(rt *Runtime, raw any) any {
	if br, ok := raw.(BindingRef); ok {
		return rt.GetState(br.Var)
	}
	return raw
}

func propString(node *ComponentNode, key string) string {
	if node == nil || node.Props == nil {
		return ""
	}
	if s, ok := node.Props[key].(string); ok {
		return s
	}
	return ""
}

func propFloat32(node *ComponentNode, key string, def float32) float32 {
	if node == nil || node.Props == nil {
		return def
	}
	if v, ok := node.Props[key].(float64); ok && v > 0 {
		return float32(v)
	}
	return def
}

func toNodeSlice(raw any) []*ComponentNode {
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]*ComponentNode, 0, len(arr))
	for _, el := range arr {
		if cn, ok := el.(*ComponentNode); ok {
			out = append(out, cn)
		}
	}
	return out
}

func mapBadgeTone(tone string) kit.BadgeTone {
	switch strings.ToLower(tone) {
	case "accent":
		return kit.BadgeAccent
	case "success", "green":
		return kit.BadgeSuccess
	case "warning":
		return kit.BadgeWarning
	case "error", "red":
		return kit.BadgeError
	case "muted", "gray":
		return kit.BadgeMuted
	default:
		return kit.BadgeNeutral
	}
}
