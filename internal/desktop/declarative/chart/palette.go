package chart

import (
	"strconv"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
)

// ChartColors holds all semantic chrome and geometry colors resolved strictly
// from theme.DerivedPalette with zero hardcoded RGB literals.
type ChartColors struct {
	Background     theme.RGBA
	PlotBackground theme.RGBA
	Border         theme.RGBA
	GridLine       theme.RGBA
	AxisLine       theme.RGBA
	TitleText      theme.RGBA
	SubText        theme.RGBA
	TickText       theme.RGBA
	BaselineLine   theme.RGBA
	BaselineMuted  theme.RGBA
	BaselineBand   theme.RGBA
	Crosshair      theme.RGBA
	TooltipBg      theme.RGBA
	TooltipBorder  theme.RGBA
	TooltipText    theme.RGBA
	WarningBadge   theme.RGBA
}

// ResolveChartColors derives all chart chrome colors strictly from palette.
func ResolveChartColors(p theme.DerivedPalette) ChartColors {
	if p.Raw.Background.A == 0 && p.Raw.Foreground.A == 0 {
		p = theme.Default().Palette()
	}
	return ChartColors{
		Background:     p.Surface1,
		PlotBackground: p.Raw.Background.Solid(),
		Border:         p.Outline,
		GridLine:       p.Outline,
		AxisLine:       p.SplitPaneBorder,
		TitleText:      p.TextMain,
		SubText:        p.TextSub,
		TickText:       p.TextSub,
		BaselineLine:   p.StatusWarning,
		BaselineMuted:  p.Neutral6,
		BaselineBand:   theme.WithOpacity(p.StatusWarning, 18),
		Crosshair:      p.Neutral5,
		TooltipBg:      p.Surface3,
		TooltipBorder:  p.SplitPaneBorder,
		TooltipText:    p.TextMain,
		WarningBadge:   p.StatusWarning,
	}
}

// SeriesPalette returns the ordered cyclic series palette derived strictly from
// theme.DerivedPalette (accent, semantic status, and ANSI palette banks).
func SeriesPalette(p theme.DerivedPalette) []theme.RGBA {
	if p.Raw.Background.A == 0 && p.Raw.Foreground.A == 0 {
		p = theme.Default().Palette()
	}
	return []theme.RGBA{
		p.Raw.Accent.Solid(),
		p.Raw.ANSI.Bright.Cyan.Solid(),
		p.StatusGreen.Solid(),
		p.StatusYellow.Solid(),
		p.Raw.ANSI.Bright.Magenta.Solid(),
		p.Raw.ANSI.Bright.Red.Solid(),
		p.Raw.ANSI.Bright.Blue.Solid(),
		p.Raw.ANSI.Normal.Green.Solid(),
	}
}

// ResolveSeriesColor maps an optional protocol ColorToken (or cyclic series
// index) strictly to a theme.DerivedPalette color.
func ResolveSeriesColor(p theme.DerivedPalette, token string, seriesIdx int) theme.RGBA {
	if p.Raw.Background.A == 0 && p.Raw.Foreground.A == 0 {
		p = theme.Default().Palette()
	}
	key := strings.ToLower(strings.TrimSpace(token))
	key = strings.ReplaceAll(key, "-", "_")

	switch key {
	case "accent", "primary":
		return p.Raw.Accent.Solid()
	case "success", "green", "status_green":
		return p.StatusGreen.Solid()
	case "warning", "amber", "status_warning":
		return p.StatusWarning.Solid()
	case "yellow", "status_yellow":
		return p.StatusYellow.Solid()
	case "error", "danger", "red", "status_error":
		return p.StatusError.Solid()
	case "blue":
		return p.Raw.ANSI.Bright.Blue.Solid()
	case "cyan":
		return p.Raw.ANSI.Bright.Cyan.Solid()
	case "magenta", "purple":
		return p.Raw.ANSI.Bright.Magenta.Solid()
	case "neutral", "muted":
		return p.Neutral6.Solid()
	case "foreground", "text":
		return p.TextMain
	}

	if strings.HasPrefix(key, "ansi.") || strings.HasPrefix(key, "ansi_") {
		idxStr := key[5:]
		if idx, err := strconv.Atoi(idxStr); err == nil && idx >= 0 && idx < 16 {
			ansi := p.Raw.ANSI.Array()
			return ansi[idx].Solid()
		}
	}

	cycle := SeriesPalette(p)
	if seriesIdx < 0 {
		seriesIdx = 0
	}
	return cycle[seriesIdx%len(cycle)]
}
