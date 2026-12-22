package diagram

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
)

// ExportSVG serializes layout into a standalone standard SVG 1.1 document
// parseable by ui.ParseSVG with zero errors using exact layout coordinates,
// arrowheads, and resolved theme colors.
func ExportSVG(layout DiagramLayout) string {
	return layout.ExportSVG()
}

// ExportSVG serializes the laid-out diagram into a standalone standard SVG
// document suitable for 8x Lightbox zoom and PNG rasterization.
func (l DiagramLayout) ExportSVG() string {
	w := l.Width
	h := l.Height
	if w <= 0 {
		w = MinNodeWidth + layoutOuterPad*2
	}
	if h <= 0 {
		h = MinNodeHeight + layoutOuterPad*2
	}

	var b strings.Builder
	b.Grow(4096)
	fmt.Fprintf(
		&b,
		`<svg xmlns="http://www.w3.org/2000/svg" width="%s" height="%s" viewBox="0 0 %s %s">`,
		fmtCoord(w), fmtCoord(h), fmtCoord(w), fmtCoord(h),
	)
	fmt.Fprintf(
		&b,
		`<rect x="0" y="0" width="%s" height="%s" rx="6" fill="%s"%s/>`,
		fmtCoord(w), fmtCoord(h), svgColorHex(l.Colors.CanvasBg), svgFillOpacityAttr(l.Colors.CanvasBg),
	)

	for _, g := range l.Groups {
		writeSVGGroupFrame(&b, g)
	}
	for _, e := range l.Edges {
		writeSVGEdge(&b, e, l.Colors)
	}
	for _, g := range l.Groups {
		writeSVGGroupTitle(&b, g)
	}
	for _, n := range l.Nodes {
		writeSVGNode(&b, n)
	}

	b.WriteString("</svg>")
	return b.String()
}

func writeSVGGroupFrame(b *strings.Builder, g GroupLayout) {
	fmt.Fprintf(
		b,
		`<rect x="%s" y="%s" width="%s" height="%s" rx="6" fill="%s"%s stroke="%s"%s stroke-width="1" stroke-dasharray="4 3"/>`,
		fmtCoord(g.Rect.X), fmtCoord(g.Rect.Y), fmtCoord(g.Rect.W), fmtCoord(g.Rect.H),
		svgColorHex(g.Colors.GroupBg), svgFillOpacityAttr(g.Colors.GroupBg),
		svgColorHex(g.Colors.GroupBorder), svgStrokeOpacityAttr(g.Colors.GroupBorder),
	)
}

func writeSVGGroupTitle(b *strings.Builder, g GroupLayout) {
	if g.Label == "" {
		return
	}
	tw := min(estimateTextWidth(g.Label, 11)+8, max(g.HeaderRect.W, 40))
	fmt.Fprintf(
		b,
		`<rect x="%s" y="%s" width="%s" height="%s" rx="3" fill="%s"%s/>`,
		fmtCoord(g.HeaderRect.X-4), fmtCoord(g.HeaderRect.Y), fmtCoord(tw), fmtCoord(g.HeaderRect.H),
		svgColorHex(g.Colors.GroupBg), svgFillOpacityAttr(g.Colors.GroupBg),
	)
	fmt.Fprintf(
		b,
		`<text x="%s" y="%s" font-family="sans-serif" font-size="11" font-weight="600" dominant-baseline="central" fill="%s"%s>%s</text>`,
		fmtCoord(g.HeaderRect.X), fmtCoord(g.HeaderRect.Y+g.HeaderRect.H/2),
		svgColorHex(g.Colors.GroupTitle), svgFillOpacityAttr(g.Colors.GroupTitle),
		escapeXMLText(g.Label),
	)
}

func writeSVGEdge(b *strings.Builder, e EdgeLayout, colors DiagramColors) {
	if len(e.Segments) == 0 {
		return
	}
	var pathData strings.Builder
	first := e.Segments[0].P0
	fmt.Fprintf(&pathData, "M %s %s", fmtCoord(first.X), fmtCoord(first.Y))
	for _, seg := range e.Segments {
		fmt.Fprintf(
			&pathData,
			" C %s %s %s %s %s %s",
			fmtCoord(seg.C1.X), fmtCoord(seg.C1.Y),
			fmtCoord(seg.C2.X), fmtCoord(seg.C2.Y),
			fmtCoord(seg.P3.X), fmtCoord(seg.P3.Y),
		)
	}
	dashAttr := ""
	if e.Style == EdgeDashed {
		dashAttr = ` stroke-dasharray="5 4"`
	}
	fmt.Fprintf(
		b,
		`<path d="%s" fill="none" stroke="%s"%s stroke-width="1.5" stroke-linecap="round"%s/>`,
		pathData.String(),
		svgColorHex(e.Color), svgStrokeOpacityAttr(e.Color),
		dashAttr,
	)
	fmt.Fprintf(
		b,
		`<polygon points="%s,%s %s,%s %s,%s" fill="%s"%s/>`,
		fmtCoord(e.Arrow[0].X), fmtCoord(e.Arrow[0].Y),
		fmtCoord(e.Arrow[1].X), fmtCoord(e.Arrow[1].Y),
		fmtCoord(e.Arrow[2].X), fmtCoord(e.Arrow[2].Y),
		svgColorHex(e.Color), svgFillOpacityAttr(e.Color),
	)
	if e.Label != "" && e.LabelRect.W > 0 {
		lr := e.LabelRect
		fmt.Fprintf(
			b,
			`<rect x="%s" y="%s" width="%s" height="%s" rx="10" fill="%s"%s stroke="%s"%s stroke-width="1"/>`,
			fmtCoord(lr.X), fmtCoord(lr.Y), fmtCoord(lr.W), fmtCoord(lr.H),
			svgColorHex(colors.EdgeLabelBg), svgFillOpacityAttr(colors.EdgeLabelBg),
			svgColorHex(colors.EdgeLabelBorder), svgStrokeOpacityAttr(colors.EdgeLabelBorder),
		)
		fmt.Fprintf(
			b,
			`<text x="%s" y="%s" font-family="sans-serif" font-size="11" text-anchor="middle" dominant-baseline="central" fill="%s"%s>%s</text>`,
			fmtCoord(lr.X+lr.W/2), fmtCoord(lr.Y+lr.H/2),
			svgColorHex(colors.EdgeLabelText), svgFillOpacityAttr(colors.EdgeLabelText),
			escapeXMLText(e.Label),
		)
	}
}

func writeSVGNode(b *strings.Builder, n NodeLayout) {
	r := n.Rect
	fillHex := svgColorHex(n.Colors.Fill)
	fillOp := svgFillOpacityAttr(n.Colors.Fill)
	strokeHex := svgColorHex(n.Colors.Border)
	strokeOp := svgStrokeOpacityAttr(n.Colors.Border)

	switch n.Shape {
	case ShapeDiamond:
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		fmt.Fprintf(
			b,
			`<polygon points="%s,%s %s,%s %s,%s %s,%s" fill="%s"%s stroke="%s"%s stroke-width="1.5"/>`,
			fmtCoord(cx), fmtCoord(r.Y),
			fmtCoord(r.X+r.W), fmtCoord(cy),
			fmtCoord(cx), fmtCoord(r.Y+r.H),
			fmtCoord(r.X), fmtCoord(cy),
			fillHex, fillOp, strokeHex, strokeOp,
		)
	case ShapeDatabase:
		ry := databaseCapRadiusY(r.H)
		rx := r.W / 2
		cx := r.X + rx
		topY := r.Y + ry
		bodyPath := svgDatabaseBodyPath(r, ry)
		fmt.Fprintf(
			b,
			`<path d="%s" fill="%s"%s stroke="%s"%s stroke-width="1.5"/>`,
			bodyPath, fillHex, fillOp, strokeHex, strokeOp,
		)
		fmt.Fprintf(
			b,
			`<ellipse cx="%s" cy="%s" rx="%s" ry="%s" fill="%s"%s stroke="%s"%s stroke-width="1.5"/>`,
			fmtCoord(cx), fmtCoord(topY), fmtCoord(rx), fmtCoord(ry),
			fillHex, fillOp, strokeHex, strokeOp,
		)
	case ShapePill:
		rad := r.H / 2
		fmt.Fprintf(
			b,
			`<rect x="%s" y="%s" width="%s" height="%s" rx="%s" ry="%s" fill="%s"%s stroke="%s"%s stroke-width="1.5"/>`,
			fmtCoord(r.X), fmtCoord(r.Y), fmtCoord(r.W), fmtCoord(r.H),
			fmtCoord(rad), fmtCoord(rad), fillHex, fillOp, strokeHex, strokeOp,
		)
	case ShapeBox:
		fmt.Fprintf(
			b,
			`<rect x="%s" y="%s" width="%s" height="%s" rx="2" fill="%s"%s stroke="%s"%s stroke-width="1.5"/>`,
			fmtCoord(r.X), fmtCoord(r.Y), fmtCoord(r.W), fmtCoord(r.H),
			fillHex, fillOp, strokeHex, strokeOp,
		)
		writeSVGAccentBar(b, r, n.Colors.AccentBar)
	default:
		fmt.Fprintf(
			b,
			`<rect x="%s" y="%s" width="%s" height="%s" rx="6" fill="%s"%s stroke="%s"%s stroke-width="1.5"/>`,
			fmtCoord(r.X), fmtCoord(r.Y), fmtCoord(r.W), fmtCoord(r.H),
			fillHex, fillOp, strokeHex, strokeOp,
		)
		writeSVGAccentBar(b, r, n.Colors.AccentBar)
	}

	writeSVGNodeText(b, n)
}

func writeSVGAccentBar(b *strings.Builder, r Rect, accent theme.RGBA) {
	barH := max(r.H-12, 8)
	fmt.Fprintf(
		b,
		`<rect x="%s" y="%s" width="3" height="%s" rx="1.5" fill="%s"%s/>`,
		fmtCoord(r.X+4), fmtCoord(r.Y+(r.H-barH)/2), fmtCoord(barH),
		svgColorHex(accent), svgFillOpacityAttr(accent),
	)
}

func writeSVGNodeText(b *strings.Builder, n NodeLayout) {
	r := n.Rect
	cx := r.X + r.W/2
	contentTop := r.Y
	contentH := r.H
	if n.Shape == ShapeDatabase {
		capOffset := databaseCapRadiusY(r.H) * 1.4
		contentTop += capOffset
		contentH = max(r.H-capOffset-4, 20)
	}

	lineCount := len(n.LabelLines)
	hasSub := n.SubtitleLine != ""
	totalH := float32(lineCount) * 16
	if hasSub {
		totalH += 15
	}
	curY := contentTop + (contentH-totalH)/2 + 8

	for _, line := range n.LabelLines {
		fmt.Fprintf(
			b,
			`<text x="%s" y="%s" font-family="sans-serif" font-size="13" font-weight="600" `+
				`text-anchor="middle" dominant-baseline="central" fill="%s"%s>%s</text>`,
			fmtCoord(cx), fmtCoord(curY),
			svgColorHex(n.Colors.Text), svgFillOpacityAttr(n.Colors.Text),
			escapeXMLText(line),
		)
		curY += 16
	}
	if hasSub {
		fmt.Fprintf(
			b,
			`<text x="%s" y="%s" font-family="sans-serif" font-size="11" `+
				`text-anchor="middle" dominant-baseline="central" fill="%s"%s>%s</text>`,
			fmtCoord(cx), fmtCoord(curY),
			svgColorHex(n.Colors.SubText), svgFillOpacityAttr(n.Colors.SubText),
			escapeXMLText(n.SubtitleLine),
		)
	}
	if n.Badge != "" && n.Shape != ShapeDiamond {
		bw := min(max(estimateTextWidth(n.Badge, 10)+10, 22), max(r.W*0.45, 32))
		bh := float32(14)
		bx := r.X + r.W - bw - 5
		by := r.Y + 4
		badgeBg := theme.WithOpacity(n.Colors.AccentBar, 18)
		fmt.Fprintf(
			b,
			`<rect x="%s" y="%s" width="%s" height="%s" rx="3" fill="%s"%s/>`,
			fmtCoord(bx), fmtCoord(by), fmtCoord(bw), fmtCoord(bh),
			svgColorHex(badgeBg), svgFillOpacityAttr(badgeBg),
		)
		fmt.Fprintf(
			b,
			`<text x="%s" y="%s" font-family="monospace" font-size="10" `+
				`text-anchor="middle" dominant-baseline="central" fill="%s"%s>%s</text>`,
			fmtCoord(bx+bw/2), fmtCoord(by+bh/2),
			svgColorHex(n.Colors.Text), svgFillOpacityAttr(n.Colors.Text),
			escapeXMLText(n.Badge),
		)
	}
}

func databaseCapRadiusY(h float32) float32 {
	return min(max(h*0.16, 6), 10)
}

func svgDatabaseBodyPath(r Rect, ry float32) string {
	rx := r.W / 2
	cx := r.X + rx
	topY := r.Y + ry
	botY := r.Y + r.H - ry
	return fmt.Sprintf(
		"M %s %s L %s %s C %s %s %s %s %s %s C %s %s %s %s %s %s L %s %s Z",
		fmtCoord(r.X), fmtCoord(topY),
		fmtCoord(r.X), fmtCoord(botY),
		fmtCoord(r.X), fmtCoord(botY+ry*bezierKappa),
		fmtCoord(cx-rx*bezierKappa), fmtCoord(botY+ry),
		fmtCoord(cx), fmtCoord(botY+ry),
		fmtCoord(cx+rx*bezierKappa), fmtCoord(botY+ry),
		fmtCoord(r.X+r.W), fmtCoord(botY+ry*bezierKappa),
		fmtCoord(r.X+r.W), fmtCoord(botY),
		fmtCoord(r.X+r.W), fmtCoord(topY),
	)
}

func svgColorHex(c theme.RGBA) string {
	return fmt.Sprintf("#%02X%02X%02X", c.R, c.G, c.B)
}

func svgFillOpacityAttr(c theme.RGBA) string {
	if c.A == 255 {
		return ""
	}
	return fmt.Sprintf(` fill-opacity="%.3f"`, float64(c.A)/255.0)
}

func svgStrokeOpacityAttr(c theme.RGBA) string {
	if c.A == 255 {
		return ""
	}
	return fmt.Sprintf(` stroke-opacity="%.3f"`, float64(c.A)/255.0)
}

func fmtCoord(v float32) string {
	return fmt.Sprintf("%.1f", v)
}

func escapeXMLText(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}
