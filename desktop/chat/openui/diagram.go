package openui

import (
	"image/color"
	"strings"

	"github.com/Rycen7822/NeoWarp/desktop/declarative/diagram"
	"github.com/Rycen7822/NeoWarp/desktop/declarative/svgview"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/egoist/mygo/ui"
)

func (rc *renderCtx) renderDiagramNode(node *ComponentNode, formName string) {
	t := rc.t
	title := propString(node, "title")
	if title == "" {
		title = node.Type
	}
	dir := diagram.ParseDirection(propString(node, "direction"))

	rawNodes := asAnySlice(node.Props["nodes"])
	rawEdges := asAnySlice(node.Props["edges"])
	rawGroups := asAnySlice(node.Props["groups"])

	actionsByNode := make(map[string]*ActionPlan, len(rawNodes))
	nodes := make([]diagram.NodeSpec, 0, len(rawNodes))
	for _, rn := range rawNodes {
		switch x := rn.(type) {
		case *ComponentNode:
			if x.Type != "DiagramNode" {
				continue
			}
			id := strings.TrimSpace(propString(x, "id"))
			if id == "" {
				continue
			}
			nodes = append(nodes, diagram.NodeSpec{
				ID:       id,
				Label:    propString(x, "label"),
				Subtitle: propString(x, "subtitle"),
				Badge:    propString(x, "badge"),
				Group:    propString(x, "group"),
				Tone:     diagram.ParseNodeTone(propString(x, "tone")),
				Shape:    diagram.ParseNodeShape(propString(x, "shape")),
			})
			if plan, ok := x.Props["action"].(*ActionPlan); ok && plan != nil {
				actionsByNode[id] = plan
			}
		case map[string]any:
			id := strings.TrimSpace(concatStringJS(x["id"]))
			if id == "" {
				continue
			}
			nodes = append(nodes, diagram.NodeSpec{
				ID:       id,
				Label:    concatStringJS(x["label"]),
				Subtitle: concatStringJS(x["subtitle"]),
				Badge:    concatStringJS(x["badge"]),
				Group:    concatStringJS(x["group"]),
				Tone:     diagram.ParseNodeTone(concatStringJS(x["tone"])),
				Shape:    diagram.ParseNodeShape(concatStringJS(x["shape"])),
			})
			if plan, ok := x["action"].(*ActionPlan); ok && plan != nil {
				actionsByNode[id] = plan
			}
		}
	}

	edges := make([]diagram.EdgeSpec, 0, len(rawEdges))
	for _, re := range rawEdges {
		switch x := re.(type) {
		case *ComponentNode:
			if x.Type != "DiagramEdge" {
				continue
			}
			edges = append(edges, diagram.EdgeSpec{
				From:  propString(x, "from"),
				To:    propString(x, "to"),
				Label: propString(x, "label"),
				Style: diagram.ParseEdgeStyle(propString(x, "style")),
			})
		case map[string]any:
			edges = append(edges, diagram.EdgeSpec{
				From:  concatStringJS(x["from"]),
				To:    concatStringJS(x["to"]),
				Label: concatStringJS(x["label"]),
				Style: diagram.ParseEdgeStyle(concatStringJS(x["style"])),
			})
		}
	}

	groups := make([]diagram.GroupSpec, 0, len(rawGroups))
	for _, rg := range rawGroups {
		switch x := rg.(type) {
		case *ComponentNode:
			if x.Type != "DiagramGroup" {
				continue
			}
			groups = append(groups, diagram.GroupSpec{
				ID:    propString(x, "id"),
				Label: propString(x, "label"),
				Tone:  diagram.ParseNodeTone(propString(x, "tone")),
			})
		case map[string]any:
			groups = append(groups, diagram.GroupSpec{
				ID:    concatStringJS(x["id"]),
				Label: concatStringJS(x["label"]),
				Tone:  diagram.ParseNodeTone(concatStringJS(x["tone"])),
			})
		}
	}

	spec := diagram.DiagramSpec{
		ID:        "openui-diagram-" + node.StatementID,
		Title:     title,
		Direction: dir,
		Nodes:     nodes,
		Edges:     edges,
		Groups:    groups,
	}

	ds := diagram.NewDiagramState(t)
	errSig := ui.NewSignal("")
	specSig := ui.NewSignal(&spec)
	ui.Watch(specSig.Get, func(cur, _ *diagram.DiagramSpec) {
		if err := ds.SetSpec(*cur); err != nil {
			errSig.Set(err.Error())
		}
	})

	var onLightbox func(lbTitle string, doc *ui.SVG, rawPNG []byte, w, h float32)
	if rc.onPreviewLightbox != nil {
		onLightbox = func(lbTitle string, doc *ui.SVG, rawPNG []byte, w, h float32) {
			if len(rawPNG) == 0 || doc == nil {
				rawSVG := ds.ExportSVG()
				if parsed, err := ui.ParseSVG([]byte(rawSVG)); err == nil && parsed != nil {
					doc = parsed
					fg := color.NRGBA{
						R: t.Palette.TextMain.R,
						G: t.Palette.TextMain.G,
						B: t.Palette.TextMain.B,
						A: t.Palette.TextMain.A,
					}
					rawPNG, w, h = svgview.RenderPNGForLightbox(doc, fg)
				}
			}
			rc.onPreviewLightbox(lbTitle, doc, rawPNG, w, h)
		}
	}

	onNodeClick := func(nodeID string) {
		if plan := actionsByNode[nodeID]; plan != nil {
			rc.rt.DispatchAction(plan, formName, rc.onAction)
		}
	}

	labels := diagram.Labels{
		Title:       title,
		DirectionTB: t.T(i18n.KeyDeclarativeDirectionTB),
		DirectionLR: t.T(i18n.KeyDeclarativeDirectionLR),
		Lightbox:    t.T(i18n.KeyDeclarativeZoomLightbox),
		ResetZoom:   t.T(i18n.KeyPreviewResetZoomTo100),
		SummaryFmt:  t.T(i18n.KeyDeclarativeDiagramNodesEdges),
	}

	frameless := rc.surfaceDepth > 0
	ui.Show(
		func() bool { return errSig.Get() != "" },
		func() { renderErrorBadge(t, errSig.Peek()) },
		func() {
			diagram.View(diagram.Props{
				State:          ds,
				Label:          "OpenUI diagram " + title,
				Labels:         labels,
				Frameless:      frameless,
				OnNodeClick:    onNodeClick,
				OnOpenLightbox: onLightbox,
			})
		},
	)
}
