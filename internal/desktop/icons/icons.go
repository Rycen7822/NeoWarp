// Package icons provides NeoWarp's clean-room 1.5px-stroke, 16x16-viewBox
// minimal linear SVG icon registry and MyGo ui.Icon rendering helpers.
package icons

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

var (
	parseOnce sync.Once
	parsedSVG map[string]*ui.SVG
)

func initParsed() {
	parseOnce.Do(func() {
		parsedSVG = make(map[string]*ui.SVG, len(canonicalSVGs))
		for name, raw := range canonicalSVGs {
			doc, err := ui.ParseSVG([]byte(raw))
			if err != nil {
				panic(fmt.Sprintf("icons: invalid built-in SVG %q: %v", name, err))
			}
			parsedSVG[name] = doc
		}
	})
}

func resolveName(name string) string {
	key := strings.ToLower(strings.TrimSpace(name))
	key = strings.ReplaceAll(key, "_", "-")
	if target, ok := iconAliases[key]; ok {
		return target
	}
	return key
}

// Names returns all canonical icon names in sorted order.
func Names() []string {
	out := make([]string, 0, len(canonicalSVGs))
	for k := range canonicalSVGs {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// RawSVG returns the raw 16x16 linear SVG markup for name, if registered.
func RawSVG(name string) (string, bool) {
	raw, ok := canonicalSVGs[resolveName(name)]
	return raw, ok
}

// Lookup returns the cached parsed MyGo *ui.SVG for name (case-insensitive,
// accepting canonical names and aliases such as "logo", "git-branch",
// "split-horizontal", and "chevron").
func Lookup(name string) (*ui.SVG, bool) {
	initParsed()
	svg, ok := parsedSVG[resolveName(name)]
	return svg, ok
}

// Logo returns the parsed original NeoWarp geometric SVG mark.
func Logo() *ui.SVG {
	svg, _ := Lookup(NeoWarp)
	return svg
}

// Render returns a MyGo ui.Icon element for name that inherits active text
// color from the surrounding UI tree. When size > 0, it pins the rendered
// element to size x size logical DIPs; when size <= 0, it inherits the active
// font size. Unknown icon names produce a safe empty ui.Icon without panicking.
func Render(name string, size float32) ui.Element {
	svg, _ := Lookup(name)
	el := ui.Icon(svg)
	if size > 0 {
		el.Style(
			style.Width(size),
			style.Height(size),
			style.NoShrink(true),
		)
	}
	return el
}
