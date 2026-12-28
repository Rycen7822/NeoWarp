// Package icons provides NeoWarp's 1.5px-stroke 16x16 linear SVG icon registry and ui.Icon helpers.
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
	parsedMu  sync.RWMutex
	parsedSVG = make(map[string]*ui.SVG)
)

func resolveName(name string) string {
	key := strings.ToLower(strings.TrimSpace(name))
	key = strings.ReplaceAll(key, "_", "-")
	if target, ok := iconAliases[key]; ok {
		return target
	}
	return key
}

func Names() []string {
	out := make([]string, 0, len(canonicalSVGs))
	for k := range canonicalSVGs {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func RawSVG(name string) (string, bool) {
	raw, ok := canonicalSVGs[resolveName(name)]
	return raw, ok
}

// Lookup returns the cached *ui.SVG for name (case-insensitive, supporting canonical names and aliases).
func Lookup(name string) (*ui.SVG, bool) {
	key := resolveName(name)
	parsedMu.RLock()
	svg, ok := parsedSVG[key]
	parsedMu.RUnlock()
	if ok {
		return svg, true
	}
	raw, exists := canonicalSVGs[key]
	if !exists {
		return nil, false
	}
	doc, err := ui.ParseSVG([]byte(raw))
	if err != nil {
		panic(fmt.Sprintf("icons: invalid built-in SVG %q: %v", key, err))
	}
	parsedMu.Lock()
	if existing, hit := parsedSVG[key]; hit {
		parsedMu.Unlock()
		return existing, true
	}
	parsedSVG[key] = doc
	parsedMu.Unlock()
	return doc, true
}

func Logo() *ui.SVG {
	svg, _ := Lookup(NeoWarp)
	return svg
}

// Render returns a ui.Icon inheriting text color (size <= 0 inherits font size; unknown names render empty).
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
