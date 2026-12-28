package desktop

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/assets/fonts"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/egoist/mygo/ui"
)

var (
	warmBundledFontsOnce sync.Once
	bundledFontsOnce     sync.Once
	bundledFontsErr      error
)

// WarmBundledFonts starts bundled Hack font registration asynchronously once.
func WarmBundledFonts() {
	warmBundledFontsOnce.Do(func() {
		go func() {
			_ = RegisterBundledFonts()
		}()
	})
}

func usesBundledHackFont(st config.Settings) bool {
	term := strings.TrimSpace(st.TerminalFont.Family)
	if term == "" || strings.EqualFold(term, config.DefaultTerminalFontFamily) {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(st.UIFont.Family), config.DefaultTerminalFontFamily)
}

// RegisterBundledFonts registers the bundled Hack monospace faces with MyGo once.
func RegisterBundledFonts() error {
	bundledFontsOnce.Do(func() {
		faces := fonts.HackFaces()
		if len(faces) == 0 {
			return
		}
		datas := make([][]byte, len(faces))
		families := make([]string, len(faces))
		for i, face := range faces {
			datas[i] = face.Data
			families[i] = face.Family
		}
		if err := ui.RegisterFonts(datas, families...); err != nil {
			bundledFontsErr = fmt.Errorf("desktop: register bundled fonts: %w", err)
		}
	})
	return bundledFontsErr
}

// AvailableFontFamilies returns sorted unique font families, always including bundled Hack when monospacedOnly.
func AvailableFontFamilies(monospacedOnly bool) []string {
	_ = RegisterBundledFonts()
	families := ui.FontFamilies()
	seen := make(map[string]struct{}, len(families)+1)
	out := make([]string, 0, len(families)+1)

	add := func(name string) {
		trimmed := strings.TrimSpace(name)
		if trimmed == "" {
			return
		}
		key := strings.ToLower(trimmed)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		out = append(out, trimmed)
	}

	for _, f := range families {
		if monospacedOnly && !f.Monospaced && !strings.EqualFold(f.Name, config.DefaultTerminalFontFamily) {
			continue
		}
		add(f.Name)
	}
	if monospacedOnly {
		add(config.DefaultTerminalFontFamily)
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i]) < strings.ToLower(out[j])
	})
	return out
}
