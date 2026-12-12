package declarative

import (
	"fmt"
	"math"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func renderChartView(rc RenderContext, custom ChartRendererFunc) ui.Element {
	spec, ok := rc.Spec.(viewsv1.ChartSpec)
	if !ok {
		return renderMissingNotice(rc.Tokens, "Invalid Chart view payload")
	}
	if err := spec.Validate(); err != nil {
		return renderMissingNotice(rc.Tokens, fmt.Sprintf("Invalid chart specification: %v", err))
	}
	if custom != nil {
		return custom(rc, spec)
	}
	return renderChartFallbackCard(rc, spec)
}

// renderChartFallbackCard renders a native semantic-token summary card for
// line/bar/scatter ChartSpec payloads until P4 research-ui registers a full
// interactive chart renderer via Registry.RegisterChartRenderer.
func renderChartFallbackCard(rc RenderContext, spec viewsv1.ChartSpec) ui.Element {
	t := kit.ResolveTokens(rc.Tokens)
	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius) * 2
	gap := float32(r.PanelRadius)

	card := ui.Column().Label("Declarative Chart Fallback Card").Style(
		s.Width(s.Fill),
		s.Padding(pad),
		s.Gap(gap),
		s.Background(kit.Color(p.Raw.Background)),
	)

	card.Children(func() {
		box := ui.Column().Style(
			s.Width(s.Fill),
			s.Padding(pad),
			s.Gap(gap),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
			s.Radius(float32(r.ControlRadius)),
		)
		box.Children(func() {
			// Header row: chart title + type badge + fallback status badge.
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Gap(gap),
			).Children(func() {
				title := spec.Title
				if title == "" {
					title = "Chart"
				}
				ui.Text(title).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextMain)),
					s.Grow(1),
					s.MinWidth(0),
				)
				kit.Badge(kit.BadgeProps{
					Tokens: t,
					Text:   strings.ToUpper(string(spec.Type)),
					Tone:   kit.BadgeAccent,
				})
				kit.Badge(kit.BadgeProps{
					Tokens: t,
					Text:   "Native Summary",
					Tone:   kit.BadgeMuted,
				})
			})

			// Axis summary row.
			axisDesc := fmt.Sprintf(
				"X: %s  \u00b7  Y: %s",
				formatAxisLabel(spec.XAxis, "x"),
				formatAxisLabel(spec.YAxis, "y"),
			)
			ui.Text(axisDesc).Style(
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextSub)),
			)

			// Series summary rows with OpenType "tnum" tabular numerals.
			if len(spec.Series) == 0 {
				ui.Text("No data series").Style(
					kit.ApplyUIFont(t.UIFont),
					s.TextColor(kit.Color(p.TextSub)),
				)
				return
			}
			for _, series := range spec.Series {
				renderChartSeriesSummaryRow(t, series)
			}
		})
	})

	return card
}

func renderChartSeriesSummaryRow(t kit.Tokens, series viewsv1.ChartSeries) {
	p := t.Palette
	r := t.Ruler
	minY, maxY, lastY, hasPts := chartSeriesYStats(series.Points)

	row := ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(float32(r.PanelRadius)),
		s.Padding(float32(r.ControlRadius), float32(r.PanelRadius)),
		s.Background(kit.Color(p.Surface2)),
		s.Radius(float32(r.ControlRadius)),
	)
	row.Children(func() {
		ui.Text(series.Name).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontWeight(s.Medium),
			s.TextColor(kit.Color(p.TextMain)),
			s.Grow(1),
			s.MinWidth(0),
			s.SingleLine(true),
		)
		if series.RunID != "" {
			kit.Badge(kit.BadgeProps{
				Tokens:  t,
				Text:    series.RunID,
				Tone:    kit.BadgeMuted,
				Tabular: true,
			})
		}
		kit.TabularText(
			fmt.Sprintf("%d pts", len(series.Points)),
			kit.ApplyUIFont(t.UIFont),
			s.TextColor(kit.Color(p.TextSub)),
		)
		if hasPts {
			kit.TabularText(
				fmt.Sprintf("min %.4g  max %.4g  last %.4g", minY, maxY, lastY),
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextMain)),
			)
		}
	})
}

func formatAxisLabel(ax viewsv1.AxisSpec, fallback string) string {
	lbl := strings.TrimSpace(ax.Label)
	if lbl == "" {
		lbl = fallback
	}
	if unit := strings.TrimSpace(ax.Unit); unit != "" {
		return fmt.Sprintf("%s (%s)", lbl, unit)
	}
	return lbl
}

func chartSeriesYStats(pts []viewsv1.ChartPoint) (minY, maxY, lastY float64, ok bool) {
	if len(pts) == 0 {
		return 0, 0, 0, false
	}
	minY = math.Inf(1)
	maxY = math.Inf(-1)
	for _, pt := range pts {
		if pt.Y < minY {
			minY = pt.Y
		}
		if pt.Y > maxY {
			maxY = pt.Y
		}
		lastY = pt.Y
	}
	return minY, maxY, lastY, true
}

func renderArtifactView(rc RenderContext) ui.Element {
	spec, ok := rc.Spec.(viewsv1.ArtifactSpec)
	if !ok {
		return renderMissingNotice(rc.Tokens, "Invalid Artifact view payload")
	}

	t := kit.ResolveTokens(rc.Tokens)
	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius) * 2
	gap := float32(r.PanelRadius)

	root := ui.Column().Label("Declarative Artifact View").Style(
		s.Width(s.Fill),
		s.Padding(pad),
		s.Gap(gap),
		s.Background(kit.Color(p.Raw.Background)),
	)

	root.Children(func() {
		card := ui.Column().Style(
			s.Width(s.Fill),
			s.Padding(pad),
			s.Gap(gap),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
			s.Radius(float32(r.ControlRadius)),
		)
		card.Children(func() {
			// Title & kind badge row.
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Gap(gap),
			).Children(func() {
				ui.Row().Style(
					s.Align(s.Center),
					s.TextColor(kit.Color(p.TextSub)),
					s.NoShrink(true),
				).Children(func() {
					icons.Render(artifactIconName(spec.Kind), float32(r.IconGlyphSize))
				})

				title := spec.Title
				if title == "" {
					title = spec.ArtifactID
				}
				if title == "" {
					title = "Artifact"
				}
				ui.Text(title).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextMain)),
					s.Grow(1),
					s.MinWidth(0),
					s.SingleLine(true),
				)

				if spec.Kind != "" {
					kit.Badge(kit.BadgeProps{
						Tokens: t,
						Text:   strings.ToUpper(string(spec.Kind)),
						Tone:   artifactBadgeTone(spec.Kind),
					})
				}
				if spec.MimeType != "" {
					kit.Badge(kit.BadgeProps{
						Tokens: t,
						Text:   spec.MimeType,
						Tone:   kit.BadgeMuted,
					})
				}
			})

			// Metadata rows: path, size (tabular), SHA256 digest, run ID.
			if spec.Path != "" {
				renderArtifactMetaRow(t, "Path", kit.ElidePathStart(spec.Path, 60), false)
			}
			renderArtifactMetaRow(t, "Size", formatArtifactBytes(spec.SizeBytes), true)
			if spec.SHA256 != "" {
				digest := spec.SHA256
				if len(digest) > 16 {
					digest = digest[:16] + "\u2026"
				}
				renderArtifactMetaRow(t, "SHA256", digest, true)
			}
			if spec.RunID != "" {
				renderArtifactMetaRow(t, "Run", spec.RunID, true)
			}

			// Visual preview placeholder/caption for image & SVG artifacts.
			if spec.Kind == viewsv1.ArtifactImage || spec.Kind == viewsv1.ArtifactSVG {
				previewBanner := ui.Row().Label("Artifact visual metadata").Style(
					s.Width(s.Fill),
					s.Padding(gap, pad),
					s.Align(s.Center),
					s.Gap(gap),
					s.Background(kit.Color(p.Surface2)),
					s.BorderWidth(float32(r.PanelSeparatorWidth)),
					s.BorderColor(kit.Color(p.Outline)),
					s.Radius(float32(r.ControlRadius)),
				)
				previewBanner.Children(func() {
					kindLabel := "Static image artifact"
					if spec.Kind == viewsv1.ArtifactSVG {
						kindLabel = "Vector SVG artifact"
					}
					ui.Text(kindLabel).Style(
						kit.ApplyUIFont(t.UIFont),
						s.TextColor(kit.Color(p.TextSub)),
					)
				})
			}

			// Safe open hook action row.
			if rc.Controller != nil {
				specCopy := spec
				ui.Row().Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Gap(gap),
				).Children(func() {
					renderActionButton(t, "Open Artifact", "Open artifact safely", true, func() {
						rc.Controller.OpenArtifact(specCopy)
					})
				})
			}
		})
	})

	return root
}

func renderArtifactMetaRow(t kit.Tokens, key, val string, tabular bool) {
	p := t.Palette
	r := t.Ruler
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(float32(r.PanelRadius)),
	).Children(func() {
		ui.Text(key).Style(
			kit.ApplyUIFont(t.UIFont),
			s.TextColor(kit.Color(p.TextSub)),
			s.Width(64),
			s.NoShrink(true),
		)
		if tabular {
			kit.TabularText(
				val,
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextMain)),
				s.Grow(1),
				s.MinWidth(0),
			)
		} else {
			ui.Text(val).TruncateStart().Style(
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextMain)),
				s.SingleLine(true),
				s.Grow(1),
				s.MinWidth(0),
			)
		}
	})
}

func artifactIconName(kind viewsv1.ArtifactKind) string {
	switch kind {
	case viewsv1.ArtifactJSON, viewsv1.ArtifactText, viewsv1.ArtifactLog:
		return icons.FileCode
	default:
		return icons.File
	}
}

func artifactBadgeTone(kind viewsv1.ArtifactKind) kit.BadgeTone {
	switch kind {
	case viewsv1.ArtifactImage, viewsv1.ArtifactSVG:
		return kit.BadgeAccent
	case viewsv1.ArtifactLog:
		return kit.BadgeWarning
	default:
		return kit.BadgeNeutral
	}
}

func formatArtifactBytes(n int64) string {
	if n < 0 {
		n = 0
	}
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case n >= gb:
		return fmt.Sprintf("%.2f GiB", float64(n)/float64(gb))
	case n >= mb:
		return fmt.Sprintf("%.2f MiB", float64(n)/float64(mb))
	case n >= kb:
		return fmt.Sprintf("%.1f KiB", float64(n)/float64(kb))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
