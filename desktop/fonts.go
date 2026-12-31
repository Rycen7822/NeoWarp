package desktop

import (
	"fmt"
	"slices"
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

	fontFamiliesOnce sync.Once
	allFontFamilies  []string
	monoFontFamilies []string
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

func loadSortedFontFamilies() {
	fontFamiliesOnce.Do(func() {
		_ = RegisterBundledFonts()
		families := ui.FontFamilies()
		seenAll := make(map[string]struct{}, len(families)+1)
		seenMono := make(map[string]struct{}, len(families)/4+1)
		allOut := make([]string, 0, len(families)+1)
		monoOut := make([]string, 0, len(families)/4+1)

		add := func(seen map[string]struct{}, dst *[]string, name string) {
			trimmed := strings.TrimSpace(name)
			if trimmed == "" {
				return
			}
			key := strings.ToLower(trimmed)
			if _, ok := seen[key]; ok {
				return
			}
			seen[key] = struct{}{}
			*dst = append(*dst, trimmed)
		}

		for _, f := range families {
			add(seenAll, &allOut, f.Name)
			if f.Monospaced || strings.EqualFold(f.Name, config.DefaultTerminalFontFamily) {
				add(seenMono, &monoOut, f.Name)
			}
		}
		add(seenMono, &monoOut, config.DefaultTerminalFontFamily)
		sort.Slice(allOut, func(i, j int) bool {
			return strings.ToLower(allOut[i]) < strings.ToLower(allOut[j])
		})
		sort.Slice(monoOut, func(i, j int) bool {
			return strings.ToLower(monoOut[i]) < strings.ToLower(monoOut[j])
		})
		allFontFamilies = allOut
		monoFontFamilies = monoOut
	})
}

// AvailableFontFamilies returns sorted unique font families, always including bundled Hack when monospacedOnly.
func AvailableFontFamilies(monospacedOnly bool) []string {
	loadSortedFontFamilies()
	if monospacedOnly {
		return slices.Clone(monoFontFamilies)
	}
	return slices.Clone(allFontFamilies)
}
