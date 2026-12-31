package openui

import (
	"encoding/xml"
	"fmt"
	"slices"
	"strings"

	"github.com/Rycen7822/NeoWarp/desktop/declarative/svgview"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
)

const maxOpenUISVGPrimitives = 256

func formatThemeRGB(c theme.RGBA) string {
	return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B)
}

func resolveSVGColorToken(raw string, pal theme.DerivedPalette) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if lower == "none" || lower == "transparent" || lower == "currentcolor" || strings.HasPrefix(lower, "url(#") {
		return trimmed
	}
	switch lower {
	case "fg", "text", "ink", "primary":
		return formatThemeRGB(pal.TextMain)
	case "muted", "sub", "secondary":
		return formatThemeRGB(pal.TextSub)
	case "bg", "surface":
		return formatThemeRGB(pal.UIChatCanvas())
	case "card", "surface2":
		return formatThemeRGB(pal.UIChatSurface())
	case "border", "outline", "line":
		return formatThemeRGB(pal.Outline)
	case "accent", "brand", "blue", "ramp-1":
		return formatThemeRGB(pal.UIAccentFill())
	case "success", "green", "ok", "ramp-2":
		return formatThemeRGB(pal.StatusGreen)
	case "warning", "warn", "amber", "yellow", "ramp-3":
		return formatThemeRGB(pal.StatusWarning)
	case "error", "danger", "red", "ramp-4":
		return formatThemeRGB(pal.StatusError)
	case "info", "cyan", "teal", "ramp-5":
		return formatThemeRGB(pal.Raw.ANSI.Normal.Cyan)
	case "purple", "magenta", "violet", "ramp-6":
		return formatThemeRGB(pal.Raw.ANSI.Normal.Magenta)
	case "ramp-7":
		return formatThemeRGB(pal.Raw.ANSI.Bright.Blue)
	case "ramp-8":
		return formatThemeRGB(pal.Raw.ANSI.Bright.Green)
	case "ramp-9":
		return formatThemeRGB(pal.Raw.ANSI.Bright.Yellow)
	}
	if _, ok := parseColorChannels(trimmed); ok {
		if strings.HasPrefix(trimmed, "#") {
			return trimmed
		}
		return "#" + trimmed
	}
	return ""
}

func escapeXMLAttr(v string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(v))
	return b.String()
}

func writeSVGAttr(b *strings.Builder, name, val string) {
	if val == "" {
		return
	}
	b.WriteByte(' ')
	b.WriteString(name)
	b.WriteString(`="`)
	b.WriteString(escapeXMLAttr(val))
	b.WriteByte('"')
}

func writeSVGNumAttr(b *strings.Builder, name string, raw any) {
	if raw == nil {
		return
	}
	if n, ok := stdNum(raw); ok {
		writeSVGAttr(b, name, formatNumberJS(n))
	}
}

func writeSVGColorAttr(b *strings.Builder, name string, raw any, pal theme.DerivedPalette) {
	if raw == nil {
		return
	}
	if col := resolveSVGColorToken(toStringJS(raw), pal); col != "" {
		writeSVGAttr(b, name, col)
	}
}

func svgArrowMarkerID(col string) string {
	clean := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(col)), "#")
	if len(clean) == 0 {
		return "arrow"
	}
	return "arrow-" + clean
}

func resolveSVGMarkerRef(raw any, strokeRaw any, pal theme.DerivedPalette, markers map[string]string) string {
	if raw == nil {
		return ""
	}
	v := strings.TrimSpace(toStringJS(raw))
	if v == "" {
		return ""
	}
	if v != "arrow" && v != "#arrow" && v != "url(#arrow)" {
		return ""
	}
	if strokeRaw != nil {
		if col := resolveSVGColorToken(toStringJS(strokeRaw), pal); strings.HasPrefix(col, "#") {
			if !strings.EqualFold(col, formatThemeRGB(pal.TextSub)) {
				id := svgArrowMarkerID(col)
				markers[id] = col
				return "url(#" + id + ")"
			}
		}
	}
	return "url(#arrow)"
}

// SerializeDeclarativeSVG serializes an OpenUI Svg node into sanitized SVG capped at 256 primitives.
func SerializeDeclarativeSVG(node *ComponentNode, pal theme.DerivedPalette) string {
	if node == nil || node.Type != "Svg" {
		return ""
	}
	viewBox := strings.TrimSpace(propString(node, "viewBox"))
	if viewBox == "" {
		viewBox = "0 0 400 240"
	}
	extraMarkers := make(map[string]string)
	var body strings.Builder
	count := 0
	for _, child := range toNodeSlice(node.Props["children"]) {
		writeSVGPrimitive(&body, child, pal, &count, extraMarkers)
		if count >= maxOpenUISVGPrimitives {
			break
		}
	}

	var b strings.Builder
	b.WriteString(`<svg xmlns="http://www.w3.org/2000/svg"`)
	writeSVGAttr(&b, "viewBox", viewBox)
	b.WriteByte('>')
	arrowColor := formatThemeRGB(pal.TextSub)
	b.WriteString(`<defs>`)
	writeArrowMarkerDef(&b, "arrow", arrowColor)
	markerIDs := make([]string, 0, len(extraMarkers))
	for id := range extraMarkers {
		markerIDs = append(markerIDs, id)
	}
	slices.Sort(markerIDs)
	for _, id := range markerIDs {
		writeArrowMarkerDef(&b, id, extraMarkers[id])
	}
	b.WriteString(`</defs>`)
	b.WriteString(body.String())
	b.WriteString(`</svg>`)
	return b.String()
}

func writeArrowMarkerDef(b *strings.Builder, id, fillColor string) {
	b.WriteString(`<marker id="`)
	b.WriteString(escapeXMLAttr(id))
	b.WriteString(`" viewBox="0 0 10 10" refX="8" refY="5" `)
	b.WriteString(`markerWidth="6" markerHeight="6" orient="auto-start-reverse">`)
	b.WriteString(`<path d="M 0 1 L 10 5 L 0 9 z" fill="`)
	b.WriteString(escapeXMLAttr(fillColor))
	b.WriteString(`"/></marker>`)
}

func writeSVGPrimitive(
	b *strings.Builder,
	node *ComponentNode,
	pal theme.DerivedPalette,
	count *int,
	markers map[string]string,
) {
	if node == nil || *count >= maxOpenUISVGPrimitives {
		return
	}
	*count++
	switch node.Type {
	case "G":
		b.WriteString(`<g`)
		writeSVGAttr(b, "transform", propString(node, "transform"))
		writeSVGColorAttr(b, "fill", node.Props["fill"], pal)
		writeSVGColorAttr(b, "stroke", node.Props["stroke"], pal)
		writeSVGNumAttr(b, "opacity", node.Props["opacity"])
		b.WriteByte('>')
		for _, ch := range toNodeSlice(node.Props["children"]) {
			writeSVGPrimitive(b, ch, pal, count, markers)
			if *count >= maxOpenUISVGPrimitives {
				break
			}
		}
		b.WriteString(`</g>`)

	case "Rect":
		b.WriteString(`<rect`)
		writeSVGNumAttr(b, "x", node.Props["x"])
		writeSVGNumAttr(b, "y", node.Props["y"])
		writeSVGNumAttr(b, "width", node.Props["width"])
		writeSVGNumAttr(b, "height", node.Props["height"])
		writeSVGNumAttr(b, "rx", node.Props["rx"])
		writeSVGColorAttr(b, "fill", node.Props["fill"], pal)
		writeSVGColorAttr(b, "stroke", node.Props["stroke"], pal)
		writeSVGNumAttr(b, "stroke-width", node.Props["strokeWidth"])
		writeSVGNumAttr(b, "opacity", node.Props["opacity"])
		b.WriteString(`/>`)

	case "Circle":
		b.WriteString(`<circle`)
		writeSVGNumAttr(b, "cx", node.Props["cx"])
		writeSVGNumAttr(b, "cy", node.Props["cy"])
		writeSVGNumAttr(b, "r", node.Props["r"])
		writeSVGColorAttr(b, "fill", node.Props["fill"], pal)
		writeSVGColorAttr(b, "stroke", node.Props["stroke"], pal)
		writeSVGNumAttr(b, "stroke-width", node.Props["strokeWidth"])
		writeSVGNumAttr(b, "opacity", node.Props["opacity"])
		b.WriteString(`/>`)

	case "Ellipse":
		b.WriteString(`<ellipse`)
		writeSVGNumAttr(b, "cx", node.Props["cx"])
		writeSVGNumAttr(b, "cy", node.Props["cy"])
		writeSVGNumAttr(b, "rx", node.Props["rx"])
		writeSVGNumAttr(b, "ry", node.Props["ry"])
		writeSVGColorAttr(b, "fill", node.Props["fill"], pal)
		writeSVGColorAttr(b, "stroke", node.Props["stroke"], pal)
		writeSVGNumAttr(b, "stroke-width", node.Props["strokeWidth"])
		writeSVGNumAttr(b, "opacity", node.Props["opacity"])
		b.WriteString(`/>`)

	case "Line":
		b.WriteString(`<line`)
		writeSVGNumAttr(b, "x1", node.Props["x1"])
		writeSVGNumAttr(b, "y1", node.Props["y1"])
		writeSVGNumAttr(b, "x2", node.Props["x2"])
		writeSVGNumAttr(b, "y2", node.Props["y2"])
		writeSVGColorAttr(b, "stroke", node.Props["stroke"], pal)
		writeSVGNumAttr(b, "stroke-width", node.Props["strokeWidth"])
		writeSVGAttr(b, "stroke-dasharray", propString(node, "strokeDasharray"))
		writeSVGAttr(b, "marker-end", resolveSVGMarkerRef(node.Props["markerEnd"], node.Props["stroke"], pal, markers))
		writeSVGNumAttr(b, "opacity", node.Props["opacity"])
		b.WriteString(`/>`)

	case "Path":
		b.WriteString(`<path`)
		writeSVGAttr(b, "d", propString(node, "d"))
		if node.Props["fill"] != nil {
			writeSVGColorAttr(b, "fill", node.Props["fill"], pal)
		} else {
			writeSVGAttr(b, "fill", "none")
		}
		writeSVGColorAttr(b, "stroke", node.Props["stroke"], pal)
		writeSVGNumAttr(b, "stroke-width", node.Props["strokeWidth"])
		writeSVGAttr(b, "stroke-dasharray", propString(node, "strokeDasharray"))
		writeSVGAttr(b, "marker-end", resolveSVGMarkerRef(node.Props["markerEnd"], node.Props["stroke"], pal, markers))
		writeSVGNumAttr(b, "opacity", node.Props["opacity"])
		b.WriteString(`/>`)

	case "Polyline":
		b.WriteString(`<polyline`)
		writeSVGAttr(b, "points", propString(node, "points"))
		if node.Props["fill"] != nil {
			writeSVGColorAttr(b, "fill", node.Props["fill"], pal)
		} else {
			writeSVGAttr(b, "fill", "none")
		}
		writeSVGColorAttr(b, "stroke", node.Props["stroke"], pal)
		writeSVGNumAttr(b, "stroke-width", node.Props["strokeWidth"])
		writeSVGAttr(b, "marker-end", resolveSVGMarkerRef(node.Props["markerEnd"], node.Props["stroke"], pal, markers))
		writeSVGNumAttr(b, "opacity", node.Props["opacity"])
		b.WriteString(`/>`)

	case "Polygon":
		b.WriteString(`<polygon`)
		writeSVGAttr(b, "points", propString(node, "points"))
		writeSVGColorAttr(b, "fill", node.Props["fill"], pal)
		writeSVGColorAttr(b, "stroke", node.Props["stroke"], pal)
		writeSVGNumAttr(b, "stroke-width", node.Props["strokeWidth"])
		writeSVGNumAttr(b, "opacity", node.Props["opacity"])
		b.WriteString(`/>`)

	case "SvgText":
		b.WriteString(`<text`)
		writeSVGNumAttr(b, "x", node.Props["x"])
		writeSVGNumAttr(b, "y", node.Props["y"])
		writeSVGNumAttr(b, "font-size", node.Props["fontSize"])
		if node.Props["fill"] != nil {
			writeSVGColorAttr(b, "fill", node.Props["fill"], pal)
		} else {
			writeSVGAttr(b, "fill", formatThemeRGB(pal.TextMain))
		}
		writeSVGAttr(b, "text-anchor", propString(node, "textAnchor"))
		writeSVGAttr(b, "font-weight", propString(node, "fontWeight"))
		b.WriteByte('>')
		_ = xml.EscapeText(b, []byte(propString(node, "text")))
		b.WriteString(`</text>`)
	}
}

func (rc *renderCtx) svgViewLabels() svgview.Labels {
	t := rc.t
	return svgview.Labels{
		Title:      t.T(i18n.KeyDeclarativeSvgTitle),
		Preview:    t.T(i18n.KeyDeclarativePreview),
		Source:     t.T(i18n.KeyDeclarativeSource),
		Copy:       t.T(i18n.KeyDeclarativeCopySource),
		Copied:     t.T(i18n.KeyCommonCopied),
		Lightbox:   t.T(i18n.KeyDeclarativeZoomLightbox),
		ResetZoom:  t.T(i18n.KeyPreviewResetZoomTo100),
		Streaming:  t.T(i18n.KeyDeclarativeSvgStreaming),
		ParseError: t.T(i18n.KeyDeclarativeSvgParseError),
		Warning:    t.T(i18n.KeyDeclarativeSvgUnsupported),
	}
}

func (rc *renderCtx) renderSVGNode(node *ComponentNode) {
	t := rc.t
	rawSVG := SerializeDeclarativeSVG(node, t.Palette)
	title := propString(node, "title")
	if title == "" {
		title = "SVG"
	}
	maxH := propFloat32(node, "height", 320)
	svgview.View(svgview.Props{
		Tokens:           t,
		Source:           rawSVG,
		Title:            title,
		Label:            "OpenUI SVG " + title,
		MaxPreviewHeight: maxH,
		Streaming:        rc.doc != nil && rc.doc.Streaming,
		Frameless:        rc.surfaceDepth > 0,
		Labels:           rc.svgViewLabels(),
		OnOpenLightbox:   rc.onPreviewLightbox,
	})
}
