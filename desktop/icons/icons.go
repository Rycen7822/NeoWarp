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
	clean := true
	if len(name) == 0 || isASCIIWhitespace(name[0]) || isASCIIWhitespace(name[len(name)-1]) {
		clean = false
	} else {
		for i := 0; i < len(name); i++ {
			c := name[i]
			if (c >= 'A' && c <= 'Z') || c == '_' || c >= 0x80 {
				clean = false
				break
			}
		}
	}
	key := name
	if !clean {
		key = strings.ToLower(strings.TrimSpace(name))
		if strings.IndexByte(key, '_') >= 0 {
			key = strings.ReplaceAll(key, "_", "-")
		}
	}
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
	if raw, ok := canonicalSVGs[name]; ok {
		return raw, true
	}
	raw, ok := canonicalSVGs[resolveName(name)]
	return raw, ok
}

// Lookup returns the cached *ui.SVG for name (case-insensitive, supporting canonical names and aliases).
func Lookup(name string) (*ui.SVG, bool) {
	parsedMu.RLock()
	if svg, ok := parsedSVG[name]; ok {
		parsedMu.RUnlock()
		return svg, true
	}
	parsedMu.RUnlock()

	key := resolveName(name)
	if key != name {
		parsedMu.RLock()
		if svg, ok := parsedSVG[key]; ok {
			parsedMu.RUnlock()
			return svg, true
		}
		parsedMu.RUnlock()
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
