package kit

import (
	"runtime"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/egoist/mygo/plugins/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const fontAttrCacheLimit = 64

var (
	uiFontAttrMu   sync.RWMutex
	uiFontAttrMap  = make(map[config.FontSpec]s.Attr, 16)
	termFontAttrMu sync.RWMutex
	termFontMap    = make(map[config.FontSpec]s.Attr, 16)
	tabularAttr    = s.Of(s.FontFeatures(TabularFeature), s.NoWrap(true))
)

const (
	TabularFeature = "tnum"

	UIFontMinSize float32 = 11.0
	UIFontMaxSize float32 = 40.0

	TerminalFontMinSize float32 = 5.0
	TerminalFontMaxSize float32 = 25.0

	minFontWeight = 100
	maxFontWeight = 900
)

// NormalizeUIFont validates spec independently of terminal fonts; empty Family keeps OS default.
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

func ApplyUIFont(spec config.FontSpec) s.Attr {
	norm := NormalizeUIFont(spec)
	uiFontAttrMu.RLock()
	if attr, ok := uiFontAttrMap[norm]; ok {
		uiFontAttrMu.RUnlock()
		return attr
	}
	uiFontAttrMu.RUnlock()

	var attr s.Attr
	switch {
	case norm.Family != "" && norm.LineHeight > 0:
		attr = s.Of(s.Font(norm.Family), s.FontSize(norm.Size), s.FontWeight(s.Weight(norm.Weight)), s.LineHeight(norm.LineHeight))
	case norm.Family != "":
		attr = s.Of(s.Font(norm.Family), s.FontSize(norm.Size), s.FontWeight(s.Weight(norm.Weight)))
	case norm.LineHeight > 0:
		attr = s.Of(s.FontSize(norm.Size), s.FontWeight(s.Weight(norm.Weight)), s.LineHeight(norm.LineHeight))
	default:
		attr = s.Of(s.FontSize(norm.Size), s.FontWeight(s.Weight(norm.Weight)))
	}

	uiFontAttrMu.Lock()
	if len(uiFontAttrMap) >= fontAttrCacheLimit {
		clear(uiFontAttrMap)
	}
	uiFontAttrMap[norm] = attr
	uiFontAttrMu.Unlock()
	return attr
}

func ApplyUIFontTheme(th *ui.Theme, spec config.FontSpec) {
	if th == nil {
		return
	}
	norm := NormalizeUIFont(spec)
	th.Font = norm.Family
	th.FontSize = norm.Size
}

func ApplyTerminalFont(spec config.FontSpec) s.Attr {
	norm := NormalizeTerminalFont(spec)
	termFontAttrMu.RLock()
	if attr, ok := termFontMap[norm]; ok {
		termFontAttrMu.RUnlock()
		return attr
	}
	termFontAttrMu.RUnlock()

	attr := s.Of(
		s.Font(norm.Family),
		s.FontSize(norm.Size),
		s.FontWeight(s.Weight(norm.Weight)),
		s.LineHeight(norm.LineHeight),
	)
	termFontAttrMu.Lock()
	if len(termFontMap) >= fontAttrCacheLimit {
		clear(termFontMap)
	}
	termFontMap[norm] = attr
	termFontAttrMu.Unlock()
	return attr
}

func ToTerminalFont(spec config.FontSpec) terminal.Font {
	norm := NormalizeTerminalFont(spec)
	return terminal.Font{
		Family:     norm.Family,
		Size:       norm.Size,
		Weight:     norm.Weight,
		LineHeight: norm.LineHeight,
	}
}

func TabularStyle() s.Attr {
	return tabularAttr
}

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
