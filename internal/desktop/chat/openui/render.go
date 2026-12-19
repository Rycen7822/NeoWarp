package openui

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative/chart"
	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/protocol/researchv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"
)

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

const maxRenderNodes = 2000

type renderCtx struct {
	t             kit.Tokens
	mdOpts        *markdown.Options
	rt            *Runtime
	doc           *Document
	onAction      func(ActionEvent)
	renderedNodes int
	limitReached  bool
	active        bool
}

func (rc *renderCtx) runPass(fn func()) {
	if rc.active {
		fn()
		return
	}
	rc.renderedNodes = 0
	rc.limitReached = false
	rc.active = true
	defer func() { rc.active = false }()
	fn()
}

func (rc *renderCtx) claimRenderNode() bool {
	if rc.limitReached {
		return false
	}
	rc.renderedNodes++
	if rc.renderedNodes > maxRenderNodes {
		rc.limitReached = true
		renderErrorBadge(rc.t, "OpenUI render node budget exceeded")
		return false
	}
	return true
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

	mt := declarative.BuildMarkdownTheme(t)
	mt.CodeBlockRadius = kit.RadiusMD
	mt.QuoteBarWidth = 2
	mdOpts := &markdown.Options{
		Theme:              mt,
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
	rc.runPass(func() {
		if st, ok := rc.doc.Statements[rc.doc.EntryName]; ok && st != nil && st.Expr != nil {
			if !isDirectComponentExpr(rc.doc, st.Expr) && rc.renderReactiveExpr(st.Expr, rc.doc.EntryName, "", nil) {
				return
			}
		}
		if rc.doc.Root != nil {
			rc.renderNodeSafe(rc.doc.Root, "")
		}
	})
}

func (rc *renderCtx) trackDeps(deps reactiveDeps) {
	for _, v := range deps.vars {
		_ = rc.rt.Signal(v).Get()
	}
	if deps.hasQueryOrMut {
		_ = rc.rt.QueryRevision().Get()
	}
}

func (rc *renderCtx) renderDynamicDeps(deps reactiveDeps, fn func()) {
	ui.Dynamic(func() {
		rc.runPass(func() {
			rc.trackDeps(deps)
			fn()
		})
	})
}

func (rc *renderCtx) renderReactiveExpr(expr Expr, stmtID, formName string, locals map[string]any) bool {
	deps := collectReactiveDeps(rc.doc, expr)
	if deps.empty() {
		return false
	}
	rc.renderDynamicDeps(deps, func() {
		rc.renderDynamicValue(rc.evalLive(expr, stmtID, locals), formName)
	})
	return true
}

func (rc *renderCtx) evalLive(expr Expr, stmtID string, locals map[string]any) any {
	if rc.doc == nil || expr == nil {
		return nil
	}
	return newDocEvalContext(rc.doc, rc.rt, rc.doc.Streaming, locals).evalExpr(expr, stmtID, true)
}

func (rc *renderCtx) evalComponentLive(call *CallExpr, stmtID string, locals map[string]any) *ComponentNode {
	if rc.doc == nil || call == nil {
		return nil
	}
	ev := newDocEvalContext(rc.doc, rc.rt, rc.doc.Streaming, locals)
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

func (rc *renderCtx) reactiveStringGetter(node *ComponentNode, propName string) func() string {
	ex := rc.propExpr(node, propName)
	if ex == nil {
		return nil
	}
	deps := collectReactiveDeps(rc.doc, ex)
	if deps.empty() {
		return nil
	}
	stmtID := node.StatementID
	locals := node.locals
	return func() string {
		rc.trackDeps(deps)
		val := rc.evalLive(ex, stmtID, locals)
		if val == nil || val == omitted {
			return ""
		}
		return toStringJS(val)
	}
}

func (rc *renderCtx) reactiveText(node *ComponentNode, propName, fallback string, style ...s.Attr) {
	if getter := rc.reactiveStringGetter(node, propName); getter != nil {
		ui.Text(getter).Style(style...)
		return
	}
	ui.Text(fallback).Style(style...)
}

func (rc *renderCtx) reactiveTabularText(node *ComponentNode, propName, fallback string, style ...s.Attr) {
	if getter := rc.reactiveStringGetter(node, propName); getter != nil {
		kit.TabularText(getter, style...)
		return
	}
	kit.TabularText(fallback, style...)
}

func (rc *renderCtx) reactiveMicroLabel(node *ComponentNode, propName, fallback string, extra ...s.Attr) {
	t := rc.t
	if getter := rc.reactiveStringGetter(node, propName); getter != nil {
		attrs := make([]s.Attr, 0, len(extra)+3)
		attrs = append(attrs,
			s.Dynamic(func() s.Attr {
				v := getter()
				if kit.IsASCII(v) {
					return s.Of(openuiMonoMicroAttrs(t, v), s.LetterSpacing(0.6))
				}
				return openuiMonoMicroAttrs(t, v)
			}),
			s.TextColor(kit.Color(t.Palette.TextSub)),
			s.NoWrap(true),
		)
		attrs = append(attrs, extra...)
		ui.Text(func() string {
			v := getter()
			if kit.IsASCII(v) {
				return strings.ToUpper(v)
			}
			return v
		}).Style(attrs...)
		return
	}
	kit.MicroLabel(t, fallback, extra...)
}

func (rc *renderCtx) optionalReactiveText(node *ComponentNode, propName string, style ...s.Attr) {
	if getter := rc.reactiveStringGetter(node, propName); getter != nil {
		ui.Text(getter).Style(style...)
		return
	}
	if val := propString(node, propName); val != "" {
		ui.Text(val).Style(style...)
	}
}

func (rc *renderCtx) renderNodeSafe(node *ComponentNode, formName string) {
	if node == nil || !rc.claimRenderNode() {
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
		ui.Column().Role(ui.RoleGroup).Label("Card " + propString(node, "title")).Style(
			openuiSurfaceAttrs(t, kit.Color(p.Surface1), kit.Color(p.Outline), kit.RadiusMD, s.Width(s.Fill), s.Padding(12), s.Gap(8))...,
		).Children(func() {
			rc.optionalReactiveText(node, "title", openuiTextAttrs(t, kit.Color(p.TextMain), s.FontWeight(s.Semibold))...)
			rc.optionalReactiveText(node, "subtitle", openuiCompactTextAttrs(t, kit.Color(p.TextSub))...)
			rc.renderChildrenProp(node, "children", formName)
		})

	case "Header":
		ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
			rc.reactiveText(
				node,
				"title",
				propString(node, "title"),
				openuiTextAttrs(t, kit.Color(p.TextMain), s.FontSize(t.UIFont.Size+3), s.FontWeight(s.Semibold))...,
			)
			rc.optionalReactiveText(node, "subtitle", openuiCompactTextAttrs(t, kit.Color(p.TextSub))...)
		})

	case "Tabs":
		rc.renderTabsNode(node, formName)

	case "Collapsible":
		rc.renderCollapsibleNode(node, formName)

	case "Text", "TextContent":
		variant := propString(node, "variant")
		attrs := openuiTextAttrs(t, kit.Color(p.TextMain))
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
			openuiTextAttrs(t, kit.Color(p.TextMain), s.FontSize(t.UIFont.Size+delta), s.FontWeight(s.Semibold))...,
		)

	case "Stat", "KPI", "Metric":
		deltaCol := kit.Color(theme.ForegroundColorWithMinimumContrast(p.StatusGreen, p.Surface1, theme.MinContrastText))
		ui.Column().Role(ui.RoleGroup).Style(
			openuiCardAttrs(t, kit.Color(p.Surface1), s.Padding(10, 12), s.Gap(4))...,
		).Children(func() {
			rc.reactiveMicroLabel(node, "label", propString(node, "label"))
			rc.reactiveTabularText(
				node,
				"value",
				toStringJS(node.Props["value"]),
				openuiTextAttrs(t, kit.Color(p.TextMain), s.FontSize(t.UIFont.Size+4), s.FontWeight(s.Semibold))...,
			)
			rc.optionalReactiveText(node, "delta", openuiMonoMicroAttrs(t, propString(node, "delta")), s.TextColor(deltaCol))
		})

	case "Form":
		name := propString(node, "name")
		ui.Column().Role(ui.RoleGroup).Label("Form "+name).Style(s.Width(s.Fill), s.Gap(pad)).Children(func() {
			rc.renderChildrenProp(node, "children", name)
		})

	case "FormControl":
		ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
			rc.reactiveMicroLabel(node, "label", propString(node, "label"))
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
			call, stmtID, locals := node.rawExpr, node.StatementID, node.locals
			rc.renderDynamicDeps(deps, func() {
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
				kit.MicroLabel(t, lbl)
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
		border := p.UIAccentFill()
		switch propString(node, "tone") {
		case "success":
			border = p.StatusGreen
		case "warning":
			border = p.StatusWarning
		case "error":
			border = p.StatusError
		}
		ui.Column().Role(ui.RoleStatus).Style(
			openuiSurfaceAttrs(t, kit.Color(p.Surface1), kit.Color(border).Alpha(0.55), kit.RadiusMD, s.Width(s.Fill), s.Padding(10, 12), s.Gap(4))...,
		).Children(func() {
			ui.Text(propString(node, "title")).Style(openuiTextAttrs(t, kit.Color(p.TextMain), s.FontWeight(s.Semibold))...)
			if msg := propString(node, "message"); msg != "" {
				ui.Text(msg).Style(openuiTextAttrs(t, kit.Color(p.TextSub))...)
			}
		})

	case "Table":
		rc.renderTableNode(node)

	case "List":
		rc.renderListNode(node, formName)

	case "Code":
		lang := strings.TrimSpace(propString(node, "language"))
		ui.Column().Style(
			openuiCardAttrs(t, kit.Color(p.Surface1), s.Width(s.Fill), s.Overflow(s.Clip))...,
		).Children(func() {
			if lang != "" {
				ui.Row().Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Padding(4, 10),
					s.Background(kit.Color(p.Surface2)),
					s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
					s.BorderColor(kit.Color(p.Outline)),
				).Children(func() {
					kit.MicroLabel(t, lang, s.SingleLine(true))
				})
			}
			ui.Text(propString(node, "code")).Style(
				kit.ApplyTerminalFont(t.TerminalFont),
				s.TextColor(kit.Color(p.TextMain)),
				s.Padding(8, 10),
			)
		})

	case "Diff":
		renderDiffNode(t, node)

	case "Chart", "BarChart", "LineChart":
		rc.renderChartNode(node)
	}
}

func (rc *renderCtx) renderChildrenProp(node *ComponentNode, propName, formName string) {
	if rc.limitReached {
		return
	}
	chExpr := rc.propExpr(node, propName)
	if chExpr == nil {
		rc.renderDynamicValue(node.Props[propName], formName)
		return
	}
	unwrapped := unwrapRefToArray(rc.doc, chExpr)
	if arr, ok := unwrapped.(*ArrayExpr); ok {
		for _, elExpr := range arr.Elements {
			if rc.limitReached {
				break
			}
			rc.renderChildExpr(elExpr, node.StatementID, formName, node.locals)
		}
		return
	}
	if isDirectComponentExpr(rc.doc, chExpr) {
		rc.renderDynamicValue(node.Props[propName], formName)
		return
	}
	if rc.renderReactiveExpr(chExpr, node.StatementID, formName, node.locals) {
		return
	}
	rc.renderDynamicValue(node.Props[propName], formName)
}

func (rc *renderCtx) renderChildExpr(elExpr Expr, parentStmtID, formName string, locals map[string]any) {
	if rc.limitReached {
		return
	}
	if !isDirectComponentExpr(rc.doc, elExpr) && rc.renderReactiveExpr(elExpr, parentStmtID, formName, locals) {
		return
	}
	rc.renderDynamicValue(rc.evalLive(elExpr, parentStmtID, locals), formName)
}

func (rc *renderCtx) renderDynamicValue(val any, formName string) {
	if rc.limitReached {
		return
	}
	switch x := val.(type) {
	case *ComponentNode:
		rc.renderNodeSafe(x, formName)
	case []any:
		for _, el := range x {
			if rc.limitReached {
				break
			}
			if cn, ok := el.(*ComponentNode); ok {
				rc.renderNodeSafe(cn, formName)
			}
		}
	}
}

func bindPropSignal[T comparable](rt *Runtime, raw any, conv func(any) T) (*ui.Signal[T], func(T)) {
	sig := ui.NewSignal(conv(resolveBoundVal(rt, raw)))
	br, bound := raw.(BindingRef)
	if bound {
		stateSig := rt.Signal(br.Var)
		ui.Watch(
			func() T { return conv(stateSig.Get()) },
			func(v, _ T) {
				if sig.Peek() != v {
					sig.Set(v)
				}
			},
		)
	}
	writeBack := func(v T) {
		if bound {
			rt.SetState(br.Var, v)
		}
	}
	return sig, writeBack
}

func (rc *renderCtx) renderChoiceChip(a11yLabel, text string, active func() bool, onClick func()) {
	t := rc.t
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	btn := ui.Row().Role(ui.RoleButton).Label(a11yLabel).Focusable().Style(
		s.MinHeight(32),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Padding(5, 12),
		s.Radius(kit.RadiusSM),
		s.BorderWidth(sep),
		s.Cursor(s.CursorPointer),
		kit.FocusRingShadow(t),
		s.Dynamic(func() s.Attr {
			if active() {
				return s.Of(
					s.Background(kit.PrimaryFill(p)),
					s.BorderColor(kit.PrimaryFill(p)),
					s.TextColor(kit.PrimaryOnFill(p)),
				)
			}
			return s.Of(
				s.Background(kit.Color(p.Surface2)),
				s.BorderColor(kit.Color(p.Outline)),
				s.TextColor(kit.Color(p.TextMain)),
				s.Hover(s.Background(kit.Color(p.Surface3))),
			)
		}),
	)
	btn.OnClick(onClick)
	btn.Children(func() {
		ui.Text(text).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.FontWeight(s.Medium),
		)
	})
}

func (rc *renderCtx) renderGridCells(count, cols int, gap float32, renderCell func(idx int)) {
	ui.Column().Style(s.Width(s.Fill), s.Gap(gap)).Children(func() {
		for i := 0; i < count; i += cols {
			if rc.limitReached {
				break
			}
			end := min(i+cols, count)
			ui.Row().Style(s.Width(s.Fill), s.Gap(gap)).Children(func() {
				for idx := i; idx < end; idx++ {
					if rc.limitReached {
						break
					}
					cellIdx := idx
					ui.Box().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
						renderCell(cellIdx)
					})
				}
			})
		}
	})
}

func (rc *renderCtx) renderGridNode(node *ComponentNode, formName string) {
	cols := max(int(propFloat32(node, "columns", 2)), 1)
	gap := propFloat32(node, "gap", float32(rc.t.Ruler.PanelRadius))
	chExpr := unwrapRefToArray(rc.doc, rc.propExpr(node, "children"))
	if arr, ok := chExpr.(*ArrayExpr); ok {
		rc.renderGridCells(len(arr.Elements), cols, gap, func(idx int) {
			rc.renderChildExpr(arr.Elements[idx], node.StatementID, formName, node.locals)
		})
		return
	}
	children := toNodeSlice(node.Props["children"])
	rc.renderGridCells(len(children), cols, gap, func(idx int) {
		rc.renderNodeSafe(children[idx], formName)
	})
}

func (rc *renderCtx) renderCollapsibleNode(node *ComponentNode, formName string) {
	t := rc.t
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	openSig, writeOpen := bindPropSignal(rc.rt, node.Props["open"], toBool)
	co := ui.CollapsibleBase(openSig)
	co.Trigger.Label(propString(node, "title")).Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(6),
		s.Padding(6, 10),
		s.Radius(kit.RadiusSM),
		s.Background(kit.Color(p.Surface2)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(kit.Color(p.Surface3))),
		kit.FocusRing(t),
	).OnClick(func() {
		next := !openSig.Peek()
		openSig.Set(next)
		writeOpen(next)
	}).Children(func() {
		ui.Show(openSig, func() { icons.Render(icons.ChevronDown, 15) }, func() { icons.Render(icons.ChevronRight, 15) })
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
		panel.Style(
			s.Width(s.Fill),
			s.Margin(2, 0, 0, 8),
			s.Padding(4, 0, 4, 10),
			s.BorderWidth(0, 0, 0, sep),
			s.BorderColor(kit.Color(p.Outline)),
			s.Gap(6),
		)
		rc.renderChildrenProp(node, "children", formName)
	})
}

func (rc *renderCtx) renderTabsNode(node *ComponentNode, formName string) {
	r := rc.t.Ruler
	items := toNodeSlice(node.Props["items"])
	if len(items) == 0 {
		return
	}
	firstVal := propString(items[0], "value")
	active, writeActive := bindPropSignal(rc.rt, node.Props["value"], func(raw any) string {
		if v := concatStringJS(raw); v != "" {
			return v
		}
		return firstVal
	})
	ui.Column().Style(s.Width(s.Fill), s.Gap(float32(r.PanelRadius))).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
			for _, it := range items {
				if !rc.claimRenderNode() {
					break
				}
				val := propString(it, "value")
				lbl := propString(it, "label")
				rc.renderChoiceChip(
					"Tab "+lbl,
					lbl,
					func() bool { return active.Get() == val },
					func() {
						active.Set(val)
						writeActive(val)
					},
				)
			}
		})
		ui.Dynamic(func() {
			rc.runPass(func() {
				cur := active.Get()
				for _, it := range items {
					if propString(it, "value") == cur {
						rc.renderChildrenProp(it, "children", formName)
						break
					}
				}
			})
		})
	})
}

func (rc *renderCtx) renderTableNode(node *ComponentNode) {
	t := rc.t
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
	sep := float32(r.PanelSeparatorWidth)
	ui.Box().Style(s.Width(s.Fill), s.Overflow(s.ScrollX)).Children(func() {
		ui.Column().Role(ui.RoleTable).Label("OpenUI table").Style(
			s.Width(s.Fill),
			s.Radius(kit.RadiusMD),
			s.BorderWidth(sep),
			s.BorderColor(kit.Color(p.Outline)),
			s.Overflow(s.Clip),
		).Children(func() {
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Padding(6, 10),
				s.Gap(10),
				s.Background(kit.Color(p.Surface2)),
				s.BorderWidth(0, 0, sep, 0),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				for _, c := range cols {
					kit.MicroLabel(t, propString(c, "label"), s.Grow(1), s.MinWidth(0), s.SingleLine(true))
				}
			})
			for ri := 0; ri < rowCount; ri++ {
				if !rc.claimRenderNode() {
					break
				}
				rowAttrs := []s.Attr{
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Padding(6, 10),
					s.Gap(10),
					s.Background(kit.Color(p.Raw.Background)),
				}
				if ri > 0 {
					rowAttrs = append(rowAttrs, s.BorderWidth(sep, 0, 0, 0), s.BorderColor(kit.Color(p.Outline).Alpha(0.65)))
				}
				ui.Row().Style(rowAttrs...).Children(func() {
					for ci := range cols {
						cell := ""
						if ri < len(colData[ci]) && colData[ci][ri] != nil {
							cell = toStringJS(colData[ci][ri])
						}
						ui.Text(cell).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontFeatures(kit.TabularFeature),
							s.TextColor(kit.Color(p.TextMain)),
							s.Grow(1),
							s.MinWidth(0),
						)
					}
				})
			}
		})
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
			if rc.limitReached {
				break
			}
			if cn, ok := item.(*ComponentNode); ok {
				rc.renderNodeSafe(cn, formName)
				continue
			}
			if item != nil {
				if !rc.claimRenderNode() {
					break
				}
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
	sep := float32(t.Ruler.PanelSeparatorWidth)
	path := propString(node, "path")
	patch := propString(node, "patch")
	box := ui.Column().Label("OpenUI diff " + path).Style(
		openuiCardAttrs(t, kit.Color(p.Raw.Background), s.Width(s.Fill), s.Overflow(s.Clip))...,
	)
	box.Children(func() {
		if path != "" {
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Padding(4, 10),
				s.Background(kit.Color(p.Surface2)),
				s.BorderWidth(0, 0, sep, 0),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				ui.Text(path).Style(openuiMonoMicroAttrs(t, path), s.TextColor(kit.Color(p.TextSub)), s.SingleLine(true))
			})
		}
		ui.Box().Style(s.Width(s.Fill), s.MaxHeight(360), s.Overflow(s.Scroll)).Children(func() {
			if files, err := editor.ParsePatch(patch); err == nil && len(files) > 0 {
				norm := kit.NormalizeTerminalFont(t.TerminalFont)
				ds := &editor.DiffState{
					Layout:         editor.DiffUnified,
					Editable:       false,
					FitContent:     true,
					KeepScrollbars: false,
					Font:           editor.Font{Family: norm.Family, Size: norm.Size},
					LineHeight:     norm.LineHeight,
					Theme:          declarative.BuildDiffEditorTheme(t),
				}
				ds.SetPatch(files[0])
				editor.DiffView(ds).Style(s.Width(s.Fill))
				return
			}
			ui.Text(patch).Style(kit.ApplyTerminalFont(t.TerminalFont), s.TextColor(kit.Color(p.TextMain)), s.Padding(8))
		})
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
	name := propString(node, "name")
	placeholder := propString(node, "placeholder")
	compType := "input"
	if multi {
		compType = "textarea"
	}
	valSig, writeVal := bindPropSignal(rc.rt, node.Props["value"], concatStringJS)
	errSig := ui.NewSignal("")
	rules, _ := node.Props["rules"].(map[string]any)

	onEdit := func() {
		v := valSig.Peek()
		if ok, msg := ValidateField(rules, v); !ok {
			errSig.Set(msg)
		} else {
			errSig.Set("")
		}
		rc.rt.SetFormField(formName, name, v, compType)
		writeVal(v)
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
		styleAttrs := openuiCardAttrs(
			t,
			kit.Color(p.Raw.Background),
			kit.ApplyUIFont(t.UIFont),
			s.Width(s.Fill),
			s.Padding(5, 8),
			s.TextColor(kit.Color(p.TextMain)),
			kit.FocusRing(t),
		)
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
			errFG := theme.ForegroundColorWithMinimumContrast(p.StatusError, p.Raw.Background, theme.MinContrastText)
			ui.Text(errSig.Get).Style(openuiCompactTextAttrs(t, kit.Color(errFG))...)
		})
	})
}

func (rc *renderCtx) renderSelectNode(node *ComponentNode, formName string) {
	name := propString(node, "name")
	items := toNodeSlice(node.Props["items"])
	curSig, writeCur := bindPropSignal(rc.rt, node.Props["value"], concatStringJS)

	ui.Row().Role(ui.RoleGroup).Label("Select "+name).Style(s.Width(s.Fill), s.Wrap(true), s.Gap(4)).Children(func() {
		for _, it := range items {
			if !rc.claimRenderNode() {
				break
			}
			val := propString(it, "value")
			lbl := propString(it, "label")
			rc.renderChoiceChip(
				lbl,
				lbl,
				func() bool { return curSig.Get() == val },
				func() {
					curSig.Set(val)
					rc.rt.SetFormField(formName, name, val, "select")
					writeCur(val)
				},
			)
		}
	})
}

func (rc *renderCtx) renderBoolControlNode(node *ComponentNode, formName string, isToggle bool) {
	name := propString(node, "name")
	label := propString(node, "label")
	if label == "" {
		label = name
	}
	checkedSig, writeChecked := bindPropSignal(rc.rt, node.Props["checked"], toBool)
	onToggle := func() {
		v := checkedSig.Peek()
		comp := "checkbox"
		if isToggle {
			comp = "toggle"
		}
		rc.rt.SetFormField(formName, name, v, comp)
		writeChecked(v)
	}
	ctrlStyle := s.Of(
		kit.ApplyUIFont(rc.t.UIFont),
		s.MinHeight(kit.IconButtonCompact),
		s.TextColor(kit.Color(rc.t.Palette.TextMain)),
	)
	if isToggle {
		ui.Toggle(checkedSig, label).Style(ctrlStyle).OnChange(onToggle)
	} else {
		ui.Checkbox(checkedSig, label).Style(ctrlStyle).OnChange(onToggle)
	}
}

func (rc *renderCtx) renderButtonNode(node *ComponentNode, formName string) {
	t := rc.t
	p := t.Palette
	label := propString(node, "label")
	variant := propString(node, "variant")
	bg := kit.Color(p.Surface2)
	hoverBg := kit.Color(p.Surface3)
	if p.Raw.IsLight {
		bg = kit.ElevatedSurface(p)
		hoverBg = kit.Color(p.Surface1)
	}
	fg := kit.Color(p.TextMain)
	border := kit.Color(p.Outline)
	focusAttr := kit.FocusRing(t)
	switch variant {
	case "primary":
		bg = kit.PrimaryFill(p)
		hoverBg = kit.PrimaryHoverFill(p)
		fg = kit.PrimaryOnFill(p)
		border = kit.PrimaryFill(p)
		focusAttr = kit.FocusRingShadow(t)
	case "danger":
		dangerBg := p.Surface2
		if p.Raw.IsLight {
			dangerBg = p.UIElevatedSurface()
		}
		dangerFg := p.UIDangerText(dangerBg)
		bg = kit.Color(dangerBg)
		hoverBg = kit.Color(p.StatusError).Alpha(0.14)
		fg = kit.Color(dangerFg)
		border = kit.Color(dangerFg).Alpha(0.55)
	}
	hoverAttrs := []s.Attr{s.Background(hoverBg)}
	if variant == "primary" {
		hoverAttrs = append(hoverAttrs, s.BorderColor(hoverBg))
	}
	btn := ui.Row().Role(ui.RoleButton).Label(label).Focusable().Style(
		openuiSurfaceAttrs(
			t,
			bg,
			border,
			kit.RadiusSM,
			s.MinHeight(kit.ControlHeight),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Padding(6, 14),
			s.Cursor(s.CursorPointer),
			s.Hover(hoverAttrs...),
			focusAttr,
		)...,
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
		rc.reactiveText(node, "label", label, openuiTextAttrs(t, fg, s.FontWeight(s.Medium), s.NoWrap(true))...)
	})
}

func openuiSurfaceAttrs(t kit.Tokens, bg, border s.Color, radius float32, extra ...s.Attr) []s.Attr {
	attrs := make([]s.Attr, 0, 4+len(extra))
	attrs = append(attrs,
		s.Radius(radius),
		s.Background(bg),
		s.BorderWidth(float32(t.Ruler.PanelSeparatorWidth)),
		s.BorderColor(border),
	)
	return append(attrs, extra...)
}

func openuiCardAttrs(t kit.Tokens, bg s.Color, extra ...s.Attr) []s.Attr {
	return openuiSurfaceAttrs(t, bg, kit.Color(t.Palette.Outline), kit.RadiusMD, extra...)
}

func openuiMonoMicroAttrs(t kit.Tokens, text string) s.Attr {
	clean := strings.NewReplacer("\u00b7", " ", "\u2212", "-", "\u2026", "...", "\u2192", "->").Replace(text)
	return kit.MonoMicroAttrs(t, clean)
}

func openuiTextAttrs(t kit.Tokens, color s.Color, extra ...s.Attr) []s.Attr {
	attrs := make([]s.Attr, 0, 2+len(extra))
	attrs = append(attrs, kit.ApplyUIFont(t.UIFont), s.TextColor(color))
	return append(attrs, extra...)
}

func openuiCompactTextAttrs(t kit.Tokens, color s.Color, extra ...s.Attr) []s.Attr {
	attrs := make([]s.Attr, 0, 3+len(extra))
	attrs = append(attrs,
		kit.ApplyUIFont(t.UIFont),
		s.FontSize(kit.CompactFontSize(t.UIFont)),
		s.TextColor(color),
	)
	return append(attrs, extra...)
}

func isDirectComponentCall(call *CallExpr) bool {
	return !call.IsFunc && call.Name != "Action" && call.Name != "Query" && call.Name != "Mutation"
}

func isDirectComponentExpr(doc *Document, expr Expr) bool {
	switch x := expr.(type) {
	case *CallExpr:
		return isDirectComponentCall(x)
	case *RefExpr:
		if doc == nil || strings.HasPrefix(x.Name, "$") {
			return false
		}
		st, ok := doc.Statements[x.Name]
		if !ok || st == nil || st.Kind != StmtValue {
			return false
		}
		call, ok := st.Expr.(*CallExpr)
		return ok && isDirectComponentCall(call)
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

	var pre func(e Expr, depth int) bool
	pre = func(e Expr, depth int) bool {
		switch x := e.(type) {
		case *RefExpr:
			if strings.HasPrefix(x.Name, "$") {
				varSet[x.Name] = true
				return false
			}
			if doc == nil {
				return false
			}
			if doc.Queries[x.Name] != nil || doc.Mutations[x.Name] != nil {
				hasQM = true
				return false
			}
			if visited[x.Name] {
				return false
			}
			visited[x.Name] = true
			if st, ok := doc.Statements[x.Name]; ok && st != nil {
				walkExpr(st.Expr, depth, pre)
			}
			return false
		case *CallExpr:
			if x.Name == "Action" {
				return false
			}
			if x.IsFunc {
				if isBuiltinAction(x.Name) {
					return false
				}
				if doc != nil && doc.Library != nil {
					if _, isAct := doc.Library.LookupAction(x.Name); isAct {
						return false
					}
				}
			}
		}
		return true
	}
	walkExpr(expr, 0, pre)

	return reactiveDeps{vars: slices.Sorted(maps.Keys(varSet)), hasQueryOrMut: hasQM}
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
