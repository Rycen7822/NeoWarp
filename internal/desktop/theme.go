package desktop

import (
	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
)

// TitleBarHeight is the NeoWarp hidden titlebar and panel
// header ruler height in DIPs, matching theme.DefaultLayoutRuler().
var TitleBarHeight = theme.DefaultLayoutRuler().TitleBarHeight

// ResolveTheme resolves a config.ThemeRef to a DerivedPalette-backed theme.
// When CustomPath is set, it imports the NeoWarp 0.2.0 custom solid theme file
// and returns any non-fatal visual warnings (ignored background image / blur).
// On import error, it returns the built-in fallback alongside the error so
// callers can surface a warning without breaking startup.
func ResolveTheme(ref config.ThemeRef) (*theme.ResolvedTheme, []string, error) {
	return theme.Resolve(ref.ID, ref.CustomPath)
}
