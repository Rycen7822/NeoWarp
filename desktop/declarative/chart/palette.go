package chart

import (
	"strconv"
	"strings"

	"github.com/Rycen7822/NeoWarp/desktop/theme"
)

type ChartColors struct {
	Background         theme.RGBA
	EmbeddedBackground theme.RGBA
	PlotBackground     theme.RGBA
	Border             theme.RGBA
	GridLine           theme.RGBA
	AxisLine           theme.RGBA
	TitleText          theme.RGBA
	SubText            theme.RGBA
	TickText           theme.RGBA
	BaselineLine       theme.RGBA
	BaselineMuted      theme.RGBA
	BaselineBand       theme.RGBA
	Crosshair          theme.RGBA
	TooltipBg          theme.RGBA
	TooltipBorder      theme.RGBA
	TooltipText        theme.RGBA
	WarningBadge       theme.RGBA
	TrackFill          theme.RGBA
}

func resolvePalette(p theme.DerivedPalette) theme.DerivedPalette {
	if p.Raw.Background.A == 0 && p.Raw.Foreground.A == 0 {
		return theme.Default().Palette()
	}
	return p
}

func ResolveChartColors(p theme.DerivedPalette) ChartColors {
	p = resolvePalette(p)
	cardBG := p.Surface1
	embeddedBG := p.Raw.Background.Solid()
	gridAlpha := uint8(65)
	if !p.Raw.IsLight {
		embeddedBG = p.Surface2
		gridAlpha = 55
	}
	return ChartColors{
		Background:         cardBG,
		EmbeddedBackground: embeddedBG,
		PlotBackground:     cardBG,
		Border:             p.Outline,
		GridLine:           theme.WithOpacity(p.Outline, gridAlpha),
		AxisLine:           p.SplitPaneBorder,
		TitleText:          p.TextMain,
		SubText:            p.TextSub,
		TickText:           p.TextSub,
		BaselineLine:       p.StatusWarning,
		BaselineMuted:      p.Neutral6,
		BaselineBand:       theme.WithOpacity(p.StatusWarning, 18),
		Crosshair:          p.Neutral5,
		TooltipBg:          p.Surface3,
		TooltipBorder:      p.SplitPaneBorder,
		TooltipText:        p.TextMain,
		WarningBadge:       p.StatusWarning,
		TrackFill:          theme.WithOpacity(p.Outline, 65),
	}
}

func SeriesPalette(p theme.DerivedPalette) []theme.RGBA {
	p = resolvePalette(p)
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

func ResolveSeriesColor(p theme.DerivedPalette, token string, seriesIdx int) theme.RGBA {
	p = resolvePalette(p)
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

func ResolveStatusColor(p theme.DerivedPalette, state string) theme.RGBA {
	p = resolvePalette(p)
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "pass", "passed", "ok", "up", "healthy", "success", "operational", "green":
		return p.StatusGreen.Solid()
	case "warn", "warning", "degraded", "partial", "pending", "yellow", "amber":
		return p.StatusWarning.Solid()
	case "fail", "failed", "error", "down", "critical", "outage", "red":
		return p.StatusError.Solid()
	case "running", "in_progress", "info", "active", "accent", "blue":
		return p.Raw.Accent.Solid()
	default:
		return p.Neutral6.Solid()
	}
}

func ResolveDeltaColor(p theme.DerivedPalette, delta float64, goodWhen GoodWhen) theme.RGBA {
	p = resolvePalette(p)
	if delta == 0 || goodWhen == "neutral" {
		return p.Neutral6.Solid()
	}
	isPositive := delta > 0
	if goodWhen == GoodWhenDown {
		isPositive = !isPositive
	}
	if isPositive {
		return p.StatusGreen.Solid()
	}
	return p.StatusError.Solid()
}

// ResolveHeatmapColor maps t in [0, 1] onto a sequential scale derived from p.
func ResolveHeatmapColor(p theme.DerivedPalette, t float64) theme.RGBA {
	p = resolvePalette(p)
	if t < 0 {
		t = 0
	}
	if t > 1 {
		t = 1
	}
	base := p.Surface2
	if p.Raw.IsLight {
		base = p.Surface1
	}
	pct := uint8(10 + t*85)
	return theme.Blend(base.Solid(), theme.WithOpacity(p.Raw.Accent.Solid(), pct))
}

func ResolveHeatmapEmptyColor(p theme.DerivedPalette) theme.RGBA {
	p = resolvePalette(p)
	return theme.WithOpacity(p.Outline, 35)
}

func AreaFillColor(c theme.RGBA, opacityPct uint8) theme.RGBA {
	return theme.WithOpacity(c.Solid(), opacityPct)
}

func ContrastingLabelColor(p theme.DerivedPalette, bg theme.RGBA) theme.RGBA {
	p = resolvePalette(p)
	return theme.PickBestForegroundColor(bg, p.Raw.Background.Solid(), p.TextMain, 4.5)
}
