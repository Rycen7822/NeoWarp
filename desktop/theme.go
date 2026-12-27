package desktop

import (
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
)

var TitleBarHeight = theme.DefaultLayoutRuler().TitleBarHeight

// ResolveTheme resolves ref (importing CustomPath when set) and returns any non-fatal warnings.
// On import error, it returns the built-in fallback alongside the error.
func ResolveTheme(ref config.ThemeRef) (*theme.ResolvedTheme, []string, error) {
	return theme.Resolve(ref.ID, ref.CustomPath)
}

// ResolveThemeWithDataDir resolves CustomPath, a discovered theme in <dataDir>/themes/*.json, or a built-in preset.
func ResolveThemeWithDataDir(ref config.ThemeRef, dataDir string) (*theme.ResolvedTheme, []string, error) {
	return theme.ResolveWithDataDir(ref.ID, ref.CustomPath, dataDir)
}
