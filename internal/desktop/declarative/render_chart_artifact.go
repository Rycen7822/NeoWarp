package declarative

import (
	"fmt"
	"math"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func renderChartView(rc RenderContext, custom ChartRendererFunc) ui.Element {
	t := kit.ResolveTokens(rc.Tokens)
	spec, ok := rc.Spec.(viewsv1.ChartSpec)
	if !ok {
		return renderMissingNotice(rc.Tokens, t.T(i18n.KeyDeclarativeInvalidChartViewPayload))
	}
	if err := spec.Validate(); err != nil {
		return renderMissingNotice(rc.Tokens, t.Tf(i18n.KeyDeclarativeInvalidChartSpecificationV, err))
	}
	if custom != nil {
		return custom(rc, spec)
	}
	return renderChartFallbackCard(rc, spec)
}

func renderChartFallbackCard(rc RenderContext, spec viewsv1.ChartSpec) ui.Element {
	t := kit.ResolveTokens(rc.Tokens)
	p := t.Palette
	gap := float32(t.Ruler.PanelRadius)

	return renderSurfaceCard(t, "Declarative Chart Fallback Card", func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(gap),
		).Children(func() {
			title := spec.Title
			if title == "" {
				title = t.T(i18n.KeyDeclarativeChart)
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
				Text:   t.T(i18n.KeyDeclarativeNativeSummary),
				Tone:   kit.BadgeMuted,
			})
		})

		axisDesc := fmt.Sprintf(
			"X: %s  \u00b7  Y: %s",
			formatAxisLabel(spec.XAxis, "x"),
			formatAxisLabel(spec.YAxis, "y"),
		)
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Wrap(true),
			s.Gap(8),
			s.Padding(0, 0, 8, 0),
			s.BorderWidth(0, 0, float32(t.Ruler.PanelSeparatorWidth), 0),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			kit.MicroLabel(t, t.T(i18n.KeyDeclarativeAxes))
			kit.TabularText(
				axisDesc,
				kit.MonoMicroAttrs(t, axisDesc),
				s.TextColor(kit.Color(p.TextSub)),
			)
		})

		if len(spec.Series) == 0 {
			ui.Text(t.T(i18n.KeyDeclarativeNoDataSeries)).Style(
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextSub)),
			)
			return
		}
		for _, series := range spec.Series {
			renderChartSeriesSummaryRow(t, series)
		}
	})
}

func renderSurfaceCard(t kit.Tokens, label string, body func()) ui.Element {
	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius) * 2
	gap := float32(r.PanelRadius)

	root := ui.Column().Label(label).Style(
		s.Width(s.Fill),
		s.Padding(pad),
		s.Gap(gap),
		s.Background(kit.Color(p.Raw.Background)),
	)
	root.Children(func() {
		ui.Column().Style(
			s.Width(s.Fill),
			s.Padding(14),
			s.Gap(gap),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
			s.Radius(kit.RadiusMD),
		).Children(body)
	})
	return root
}

func renderChartSeriesSummaryRow(t kit.Tokens, series viewsv1.ChartSeries) {
	p := t.Palette
	r := t.Ruler
	minY, maxY, lastY, hasPts := chartSeriesYStats(series.Points)

	ptsText := t.Tf(i18n.KeyDeclarativeDPts, len(series.Points))
	row := ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(float32(r.PanelRadius)),
		s.Padding(6, 10),
		s.Background(kit.Color(p.Surface2)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(p.Outline)),
		s.Radius(kit.RadiusSM),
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
			ptsText,
			kit.MonoMicroAttrs(t, ptsText),
			s.TextColor(kit.Color(p.TextSub)),
		)
		if hasPts {
			statsText := t.Tf(i18n.KeyDeclarativeMin4gMax4gLast, minY, maxY, lastY)
			kit.TabularText(
				statsText,
				kit.MonoMicroAttrs(t, statsText),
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
	t := kit.ResolveTokens(rc.Tokens)
	spec, ok := rc.Spec.(viewsv1.ArtifactSpec)
	if !ok {
		return renderMissingNotice(rc.Tokens, t.T(i18n.KeyDeclarativeInvalidArtifactViewPayload))
	}

	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius) * 2
	gap := float32(r.PanelRadius)

	return renderSurfaceCard(t, "Declarative Artifact View", func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(gap),
			s.Padding(0, 0, 8, 0),
			s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			ui.Row().Style(
				s.Align(s.Center),
				s.TextColor(kit.Color(p.TextSub)),
				s.NoShrink(true),
			).Children(func() {
				icons.Render(artifactIconName(spec.Kind), kit.IconSizeChrome)
			})

			title := spec.Title
			if title == "" {
				title = spec.ArtifactID
			}
			if title == "" {
				title = t.T(i18n.KeyDeclarativeArtifact)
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

		if spec.Path != "" {
			renderArtifactMetaRow(t, t.T(i18n.KeyDeclarativePath), kit.ElidePathStart(spec.Path, 60), false)
		}
		renderArtifactMetaRow(t, t.T(i18n.KeyDeclarativeSize), formatArtifactBytes(spec.SizeBytes), true)
		if spec.SHA256 != "" {
			digest := spec.SHA256
			if len(digest) > 16 {
				digest = digest[:16] + "\u2026"
			}
			renderArtifactMetaRow(t, "SHA256", digest, true)
		}
		if spec.RunID != "" {
			renderArtifactMetaRow(t, t.T(i18n.KeyApprovalsRun), spec.RunID, true)
		}

		if spec.Kind == viewsv1.ArtifactImage || spec.Kind == viewsv1.ArtifactSVG {
			previewBanner := ui.Row().Label("Artifact visual metadata").Style(
				s.Width(s.Fill),
				s.Padding(8, pad),
				s.Align(s.Center),
				s.Gap(gap),
				s.Background(kit.Color(p.Surface2)),
				s.BorderWidth(float32(r.PanelSeparatorWidth)),
				s.BorderColor(kit.Color(p.Outline)),
				s.Radius(kit.RadiusMD),
			)
			previewBanner.Children(func() {
				kindLabel := t.T(i18n.KeyDeclarativeStaticImageArtifact)
				if spec.Kind == viewsv1.ArtifactSVG {
					kindLabel = t.T(i18n.KeyDeclarativeVectorSvgArtifact)
				}
				ui.Text(kindLabel).Style(
					kit.ApplyUIFont(t.UIFont),
					s.TextColor(kit.Color(p.TextSub)),
				)
			})
		}

		if rc.Controller != nil {
			specCopy := spec
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Gap(gap),
			).Children(func() {
				renderActionButton(t, t.T(i18n.KeyDeclarativeOpenArtifact), "Open artifact safely", true, func() {
					rc.Controller.OpenArtifact(specCopy)
				})
			})
		}
	})
}

func renderArtifactMetaRow(t kit.Tokens, key, val string, tabular bool) {
	p := t.Palette
	r := t.Ruler
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(float32(r.PanelRadius)),
		s.Padding(4, 0),
		s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
		s.BorderColor(kit.Color(p.Outline).Alpha(0.55)),
	).Children(func() {
		kit.MicroLabel(t, key, s.FontSize(kit.MicroFontMinSize), s.Width(72), s.NoShrink(true))
		if tabular {
			kit.TabularText(
				val,
				kit.MonoMicroAttrs(t, val),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextMain)),
				s.Grow(1),
				s.MinWidth(0),
			)
		} else {
			ui.Text(val).TruncateStart().Style(
				kit.MonoMicroAttrs(t, val),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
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
