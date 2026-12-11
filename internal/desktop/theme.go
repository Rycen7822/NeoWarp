package desktop

import (
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

// TitleBarHeight is the NeoWarp 0.2.0 aligned hidden titlebar and panel
// header ruler height in DIPs (§3.4), matching theme.DefaultLayoutRuler().
const TitleBarHeight = 34

// ResolveTheme resolves a config.ThemeRef to a DerivedPalette-backed theme.
// When CustomPath is set, it imports the NeoWarp 0.2.0 custom solid theme file
// and returns any non-fatal visual warnings (ignored background image / blur).
// On import error, it returns the built-in fallback alongside the error so
// callers can surface a warning without breaking startup.
func ResolveTheme(ref config.ThemeRef) (*theme.ResolvedTheme, []string, error) {
	if customPath := strings.TrimSpace(ref.CustomPath); customPath != "" {
		res, err := theme.ImportThemeFile(customPath)
		if err == nil {
			return theme.NewTheme(res.Input), res.Warnings, nil
		}
		fallback := theme.ResolveBuiltin(ref.ID)
		return fallback, []string{fmt.Sprintf("theme import fallback: %v", err)}, err
	}
	return theme.ResolveBuiltin(ref.ID), nil, nil
}

// CampbellUITheme builds the Windows Terminal Campbell dark UI theme
// strictly from internal/desktop/theme derivation (zero hardcoded RGBs).
func CampbellUITheme() *ui.Theme {
	return theme.ToUITheme(theme.Campbell().Palette())
}

// CampbellTerminalTheme builds the Windows Terminal Campbell 16-color terminal
// theme synchronized with CampbellUITheme.
func CampbellTerminalTheme() *terminal.Theme {
	return theme.ToTerminalTheme(theme.Campbell().Palette())
}

// CampbellEditorTheme derives a Campbell-aligned ui/editor and DiffView theme
// synchronized with CampbellUITheme and the theme's Codex diff palette.
func CampbellEditorTheme(uiTheme *ui.Theme) *editor.Theme {
	return theme.ToEditorTheme(theme.Campbell().Palette(), uiTheme)
}
