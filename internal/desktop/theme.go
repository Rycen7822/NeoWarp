package desktop

import (
	"github.com/egoist/mygo/plugins/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

const (
	// TitleBarHeight is the NeoWarp 0.2.0 aligned hidden titlebar and panel
	// header ruler height in DIPs (§3.4).
	TitleBarHeight = 34

	// Campbell baseline tokens aligned with Windows Terminal Campbell (§3.4).
	CampbellBackground = "#0C0C0C"
	CampbellForeground = "#CCCCCC"
	CampbellAccent     = "#3B78FF"

	campbellSurface1   = "#151515"
	campbellSurface2   = "#1F1F1F"
	campbellSurface3   = "#282828"
	campbellBorder     = "#323232"
	campbellTextMuted  = "#818181"
	campbellAccentHov  = "#5B8FFF"
	campbellAccentDown = "#2E63DB"
)

// CampbellUITheme builds the Windows Terminal Campbell dark UI theme
// (#0C0C0C / #CCCCCC / #3B78FF) with derived surface tokens matching §3.4.
func CampbellUITheme() *ui.Theme {
	t := ui.DarkTheme()
	t.Dark = true
	t.Background = s.Hex(CampbellBackground)
	t.Surface = s.Hex(campbellSurface1)
	t.SurfaceHover = s.Hex(campbellSurface2)
	t.SurfacePressed = s.Hex(campbellSurface3)
	t.Border = s.Hex(campbellBorder)
	t.Text = s.Hex(CampbellForeground)
	t.TextMuted = s.Hex(campbellTextMuted)
	t.Accent = s.Hex(CampbellAccent)
	t.AccentHover = s.Hex(campbellAccentHov)
	t.AccentPressed = s.Hex(campbellAccentDown)
	t.AccentText = s.Hex(CampbellBackground)
	t.Selection = s.RGBA(59, 120, 255, 0.35)
	t.Focus = s.RGBA(59, 120, 255, 0.65)
	t.Radius = 4
	return t
}

// CampbellTerminalTheme builds the Windows Terminal Campbell 16-color terminal
// theme synchronized with CampbellUITheme.
func CampbellTerminalTheme() *terminal.Theme {
	return &terminal.Theme{
		Foreground:         s.Hex(CampbellForeground),
		Background:         s.Hex(CampbellBackground),
		Cursor:             s.Hex("#FFFFFF"),
		CursorText:         s.Hex(CampbellBackground),
		Selection:          s.RGBA(59, 120, 255, 0.35),
		Search:             s.RGBA(249, 241, 165, 0.40),
		SearchText:         s.Hex(CampbellBackground),
		SearchSelected:     s.Hex(CampbellAccent),
		SearchSelectedText: s.Hex("#FFFFFF"),
		Palette: [16]s.Color{
			s.Hex("#0C0C0C"), // black
			s.Hex("#C50F1F"), // red
			s.Hex("#13A10E"), // green
			s.Hex("#C19C00"), // yellow
			s.Hex("#0037DA"), // blue
			s.Hex("#881798"), // magenta
			s.Hex("#3A96DD"), // cyan
			s.Hex("#CCCCCC"), // white
			s.Hex("#767676"), // bright black
			s.Hex("#E74856"), // bright red
			s.Hex("#16C60C"), // bright green
			s.Hex("#F9F1A5"), // bright yellow
			s.Hex("#3B78FF"), // bright blue
			s.Hex("#B4009E"), // bright magenta
			s.Hex("#61D6D6"), // bright cyan
			s.Hex("#F2F2F2"), // bright white
		},
	}
}

// CampbellEditorTheme derives a Campbell-aligned ui/editor and DiffView theme
// with Codex dark diff hues.
func CampbellEditorTheme(uiTheme *ui.Theme) *editor.Theme {
	if uiTheme == nil {
		uiTheme = CampbellUITheme()
	}
	et := editor.DefaultTheme(uiTheme)
	et.Background = s.Hex(CampbellBackground)
	et.Text = s.Hex(CampbellForeground)
	et.Cursor = s.Hex(CampbellAccent)
	et.Selection = s.RGBA(59, 120, 255, 0.35)
	et.Added = s.Hex("#3FB950")
	et.Deleted = s.Hex("#F85149")
	et.Modified = s.Hex(CampbellAccent)
	return et
}
