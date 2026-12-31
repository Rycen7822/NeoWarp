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

type boundedCache[K comparable, V any] struct {
	mu    sync.RWMutex
	limit int
	items map[K]V
}

func newBoundedCache[K comparable, V any](limit, initCap int) boundedCache[K, V] {
	return boundedCache[K, V]{
		limit: limit,
		items: make(map[K]V, initCap),
	}
}

func (c *boundedCache[K, V]) get(key K) (V, bool) {
	c.mu.RLock()
	v, ok := c.items[key]
	c.mu.RUnlock()
	return v, ok
}

func (c *boundedCache[K, V]) len() int {
	c.mu.RLock()
	n := len(c.items)
	c.mu.RUnlock()
	return n
}

func (c *boundedCache[K, V]) put(key K, val V) V {
	c.mu.Lock()
	if existing, ok := c.items[key]; ok {
		c.mu.Unlock()
		return existing
	}
	if len(c.items) >= c.limit {
		clear(c.items)
	}
	c.items[key] = val
	c.mu.Unlock()
	return val
}

var (
	uiFontAttrCache   = newBoundedCache[config.FontSpec, s.Attr](fontAttrCacheLimit, 16)
	termFontAttrCache = newBoundedCache[config.FontSpec, s.Attr](fontAttrCacheLimit, 16)
	tabularAttr       = s.Of(s.FontFeatures(TabularFeature), s.NoWrap(true))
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
	if attr, ok := uiFontAttrCache.get(norm); ok {
		return attr
	}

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
	return uiFontAttrCache.put(norm, attr)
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
	if attr, ok := termFontAttrCache.get(norm); ok {
		return attr
	}
	attr := s.Of(
		s.Font(norm.Family),
		s.FontSize(norm.Size),
		s.FontWeight(s.Weight(norm.Weight)),
		s.LineHeight(norm.LineHeight),
	)
	return termFontAttrCache.put(norm, attr)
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
