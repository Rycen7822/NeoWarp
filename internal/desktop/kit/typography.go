package kit

import (
	"runtime"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/egoist/mygo/plugins/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	// TabularFeature enables OpenType tabular numerals ("tnum") so counters,
	// line numbers, diff badges, and metric columns stay vertically aligned.
	TabularFeature = "tnum"

	// UI font bounds from fixtures/ui-reference/ui-tokens.json.
	UIFontMinSize float32 = 8.0
	UIFontMaxSize float32 = 32.0

	// Terminal font bounds from fixtures/ui-reference/ui-tokens.json.
	TerminalFontMinSize float32 = 5.0
	TerminalFontMaxSize float32 = 25.0

	// CSS font weight bounds.
	minFontWeight = 100
	maxFontWeight = 900
)

// NormalizeUIFont returns a validated UI font specification completely
// independent of terminal font settings. An empty Family preserves the OS
// system UI default (with system CJK fallback).
func NormalizeUIFont(spec config.FontSpec) config.FontSpec {
	out := config.FontSpec{
		Family:     strings.TrimSpace(spec.Family),
		Size:       spec.Size,
		Weight:     spec.Weight,
		LineHeight: spec.LineHeight,
	}
	if out.Size <= 0 {
		out.Size = config.DefaultUIFontSize
	}
	out.Size = clampFloat32(out.Size, UIFontMinSize, UIFontMaxSize)
	if out.Weight <= 0 {
		out.Weight = config.DefaultFontWeight
	}
	out.Weight = clampInt(out.Weight, minFontWeight, maxFontWeight)
	if out.LineHeight < 0 {
		out.LineHeight = 0
	}
	return out
}

// NormalizeTerminalFont returns a validated monospace terminal font
// specification completely independent of UI font settings.
func NormalizeTerminalFont(spec config.FontSpec) config.FontSpec {
	out := config.FontSpec{
		Family:     strings.TrimSpace(spec.Family),
		Size:       spec.Size,
		Weight:     spec.Weight,
		LineHeight: spec.LineHeight,
	}
	if out.Family == "" {
		out.Family = config.DefaultTerminalFontFamily
	}
	if out.Size <= 0 {
		if runtime.GOOS == "windows" {
			out.Size = config.DefaultTerminalFontSizeWindows
		} else {
			out.Size = config.DefaultTerminalFontSizeUnix
		}
	}
	out.Size = clampFloat32(out.Size, TerminalFontMinSize, TerminalFontMaxSize)
	if out.Weight <= 0 {
		out.Weight = config.DefaultFontWeight
	}
	out.Weight = clampInt(out.Weight, minFontWeight, maxFontWeight)
	if out.LineHeight <= 0 {
		out.LineHeight = config.DefaultTerminalLineHeight
	}
	return out
}

// ApplyUIFont builds a MyGo style.Attr applying the independent UI font
// specification (family, size, weight, and optional line height).
func ApplyUIFont(spec config.FontSpec) s.Attr {
	norm := NormalizeUIFont(spec)
	attrs := make([]s.Attr, 0, 4)
	if norm.Family != "" {
		attrs = append(attrs, s.Font(norm.Family))
	}
	attrs = append(attrs,
		s.FontSize(norm.Size),
		s.FontWeight(s.Weight(norm.Weight)),
	)
	if norm.LineHeight > 0 {
		attrs = append(attrs, s.LineHeight(norm.LineHeight))
	}
	return s.Of(attrs...)
}

// ApplyUIFontTheme writes the normalized UI font family and size onto a
// MyGo ui.Theme without altering any terminal font configuration.
func ApplyUIFontTheme(th *ui.Theme, spec config.FontSpec) {
	if th == nil {
		return
	}
	norm := NormalizeUIFont(spec)
	th.Font = norm.Family
	th.FontSize = norm.Size
}

// ApplyTerminalFont builds a MyGo style.Attr applying the independent terminal
// monospace font specification (family, size, weight, and line-height ratio).
func ApplyTerminalFont(spec config.FontSpec) s.Attr {
	norm := NormalizeTerminalFont(spec)
	return s.Of(
		s.Font(norm.Family),
		s.FontSize(norm.Size),
		s.FontWeight(s.Weight(norm.Weight)),
		s.LineHeight(norm.LineHeight),
	)
}

// ToTerminalFont converts an independent terminal config.FontSpec into a MyGo
// plugins/terminal.Font configuration.
func ToTerminalFont(spec config.FontSpec) terminal.Font {
	norm := NormalizeTerminalFont(spec)
	return terminal.Font{
		Family:     norm.Family,
		Size:       norm.Size,
		Weight:     norm.Weight,
		LineHeight: norm.LineHeight,
	}
}

// TabularStyle returns a MyGo style attribute enabling OpenType tabular
// numerals ("tnum") with single-line non-wrapping layout.
func TabularStyle() s.Attr {
	return s.Of(s.FontFeatures(TabularFeature), s.NoWrap(true))
}

// TabularText renders a MyGo ui.Text element with OpenType "tnum" tabular
// numerals enabled, suitable for counters, line numbers, and diff stats.
func TabularText[V ui.StringValue](text V, extra ...s.Attr) ui.Element {
	attrs := make([]s.Attr, 0, len(extra)+1)
	attrs = append(attrs, TabularStyle())
	attrs = append(attrs, extra...)
	return ui.Text(text).Style(attrs...)
}

func clampFloat32(v, lo, hi float32) float32 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
