package theme

import (
	"fmt"
	"strings"
)

const (
	DarkThemeID     = "dark"
	LightThemeID    = DefaultLightThemeID
	CampbellThemeID = DefaultDarkThemeID
)

func CampbellInput() ThemeInput {
	return ThemeInput{
		ID:         CampbellThemeID,
		Name:       "Windows Terminal Campbell",
		IsLight:    false,
		Background: RGB(0x0C, 0x0C, 0x0C),
		Foreground: RGB(0xCC, 0xCC, 0xCC),
		Accent:     RGB(0x3B, 0x78, 0xFF),
		Cursor:     RGB(0xFF, 0xFF, 0xFF),
		ANSI: Ansi16{
			Normal: Ansi8{
				Black:   RGB(0x0C, 0x0C, 0x0C),
				Red:     RGB(0xC5, 0x0F, 0x1F),
				Green:   RGB(0x13, 0xA1, 0x0E),
				Yellow:  RGB(0xC1, 0x9C, 0x00),
				Blue:    RGB(0x00, 0x37, 0xDA),
				Magenta: RGB(0x88, 0x17, 0x98),
				Cyan:    RGB(0x3A, 0x96, 0xDD),
				White:   RGB(0xCC, 0xCC, 0xCC),
			},
			Bright: Ansi8{
				Black:   RGB(0x76, 0x76, 0x76),
				Red:     RGB(0xE7, 0x48, 0x56),
				Green:   RGB(0x16, 0xC6, 0x0C),
				Yellow:  RGB(0xF9, 0xF1, 0xA5),
				Blue:    RGB(0x3B, 0x78, 0xFF),
				Magenta: RGB(0xB4, 0x00, 0x9E),
				Cyan:    RGB(0x61, 0xD6, 0xD6),
				White:   RGB(0xF2, 0xF2, 0xF2),
			},
		},
	}
}

func DarkInput() ThemeInput {
	return ThemeInput{
		ID:         DarkThemeID,
		Name:       "Dark",
		IsLight:    false,
		Background: RGB(0x05, 0x05, 0x05),
		Foreground: RGB(0xFF, 0xFF, 0xFF),
		Accent:     RGB(0x19, 0xAA, 0xD8),
		ANSI: Ansi16{
			Normal: Ansi8{
				Black:   RGB(0x61, 0x61, 0x61),
				Red:     RGB(0xFF, 0x82, 0x72),
				Green:   RGB(0xB4, 0xFA, 0x72),
				Yellow:  RGB(0xFE, 0xFD, 0xC2),
				Blue:    RGB(0xA5, 0xD5, 0xFE),
				Magenta: RGB(0xFF, 0x8F, 0xFD),
				Cyan:    RGB(0xD0, 0xD1, 0xFE),
				White:   RGB(0xF1, 0xF1, 0xF1),
			},
			Bright: Ansi8{
				Black:   RGB(0x8E, 0x8E, 0x8E),
				Red:     RGB(0xFF, 0xC4, 0xBD),
				Green:   RGB(0xD6, 0xFC, 0xB9),
				Yellow:  RGB(0xFE, 0xFD, 0xD5),
				Blue:    RGB(0xC1, 0xE3, 0xFE),
				Magenta: RGB(0xFF, 0xB1, 0xFE),
				Cyan:    RGB(0xE5, 0xE6, 0xFE),
				White:   RGB(0xFE, 0xFF, 0xFF),
			},
		},
	}
}

func LightInput() ThemeInput {
	return ThemeInput{
		ID:         LightThemeID,
		Name:       "Light",
		IsLight:    true,
		Background: RGB(0xFF, 0xFF, 0xFF),
		Foreground: RGB(0x11, 0x11, 0x11),
		Accent:     RGB(0x00, 0xC2, 0xFF),
		ANSI: Ansi16{
			Normal: Ansi8{
				Black:   RGB(0x21, 0x21, 0x21),
				Red:     RGB(0xC3, 0x07, 0x71),
				Green:   RGB(0x10, 0xA7, 0x78),
				Yellow:  RGB(0xA8, 0x9C, 0x14),
				Blue:    RGB(0x00, 0x8E, 0xC4),
				Magenta: RGB(0x52, 0x3C, 0x79),
				Cyan:    RGB(0x20, 0xA5, 0xBA),
				White:   RGB(0xE0, 0xE0, 0xE0),
			},
			Bright: Ansi8{
				Black:   RGB(0x21, 0x21, 0x21),
				Red:     RGB(0xFB, 0x00, 0x7A),
				Green:   RGB(0x5F, 0xD7, 0xAF),
				Yellow:  RGB(0xF3, 0xE4, 0x30),
				Blue:    RGB(0x20, 0xBB, 0xFC),
				Magenta: RGB(0x68, 0x55, 0xDE),
				Cyan:    RGB(0x4F, 0xB8, 0xCC),
				White:   RGB(0xF1, 0xF1, 0xF1),
			},
		},
	}
}

var (
	campbellResolved = NewTheme(CampbellInput())
	darkResolved     = NewTheme(DarkInput())
	lightResolved    = NewTheme(LightInput())
)

func Campbell() *ResolvedTheme { return campbellResolved }

func Dark() *ResolvedTheme { return darkResolved }

func Light() *ResolvedTheme { return lightResolved }

func Default() *ResolvedTheme { return campbellResolved }

func Builtins() []ThemeInput {
	return []ThemeInput{
		CampbellInput(),
		DarkInput(),
		LightInput(),
	}
}

func BuiltinIDs() []string {
	return []string{
		CampbellThemeID,
		DarkThemeID,
		LightThemeID,
	}
}

func LookupBuiltin(id string) (ThemeInput, bool) {
	switch normalizeThemeID(id) {
	case CampbellThemeID, "campbell":
		return CampbellInput(), true
	case DarkThemeID:
		return DarkInput(), true
	case LightThemeID:
		return LightInput(), true
	default:
		return ThemeInput{}, false
	}
}

// ResolveBuiltin returns the built-in theme for id, falling back to FallbackThemeID when unknown.
func ResolveBuiltin(id string) *ResolvedTheme {
	switch normalizeThemeID(id) {
	case CampbellThemeID, "campbell":
		return campbellResolved
	case DarkThemeID:
		return darkResolved
	case LightThemeID:
		return lightResolved
	default:
		return campbellResolved
	}
}

// Resolve loads customPath when non-empty, or resolves a built-in theme by id.
// On custom import error it still returns the built-in fallback along with a warning and the error.
func Resolve(id, customPath string) (*ResolvedTheme, []string, error) {
	if trimmed := strings.TrimSpace(customPath); trimmed != "" {
		res, err := ImportThemeFile(trimmed)
		if err == nil {
			return NewTheme(res.Input), res.Warnings, nil
		}
		fallback := ResolveBuiltin(id)
		return fallback, []string{fmt.Sprintf("theme import fallback: %v", err)}, err
	}
	return ResolveBuiltin(id), nil, nil
}

func resolvedFromCustomEntry(entry CustomThemeEntry) *ResolvedTheme {
	pal := entry.Palette
	if pal.Raw.Background.A == 0 {
		pal = Derive(entry.Input)
	}
	return &ResolvedTheme{
		palette: pal,
		ruler:   DefaultLayoutRuler(),
	}
}

func ResolveWithCustomThemes(id, customPath string, customThemes []CustomThemeEntry) (*ResolvedTheme, []string, error) {
	if strings.TrimSpace(customPath) != "" {
		return Resolve(id, customPath)
	}
	normID := normalizeThemeID(id)
	if normID != "" {
		for i := range customThemes {
			if customThemes[i].ID == normID {
				return resolvedFromCustomEntry(customThemes[i]), customThemes[i].Warnings, nil
			}
		}
	}
	return ResolveBuiltin(id), nil, nil
}

// ResolveWithDataDir resolves customPath, a discovered theme in <dataDir>/themes/*.json, or a built-in theme.
func ResolveWithDataDir(id, customPath, dataDir string) (*ResolvedTheme, []string, error) {
	if strings.TrimSpace(customPath) != "" {
		return Resolve(id, customPath)
	}
	normID := normalizeThemeID(id)
	if normID != "" && strings.TrimSpace(dataDir) != "" {
		if entry, ok := findCustomThemeByID(dataDir, normID); ok {
			return resolvedFromCustomEntry(entry), entry.Warnings, nil
		}
	}
	return ResolveBuiltin(id), nil, nil
}

func normalizeThemeID(id string) string {
	s := strings.ToLower(strings.TrimSpace(id))
	s = strings.ReplaceAll(s, "-", "_")
	s = strings.ReplaceAll(s, " ", "_")
	return s
}
