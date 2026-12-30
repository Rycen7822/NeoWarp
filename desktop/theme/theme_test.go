package theme

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestDiscoverCustomThemesValidMalformedReloadAndResolve(t *testing.T) {
	if got, err := DiscoverCustomThemes(""); err != nil || len(got) != 0 {
		t.Fatalf("DiscoverCustomThemes empty = (%v, %v), want (nil, nil)", got, err)
	}
	emptyDataDir := t.TempDir()
	if got, err := DiscoverCustomThemes(emptyDataDir); err != nil || len(got) != 0 {
		t.Fatalf("DiscoverCustomThemes missing dir = (%v, %v), want (nil, nil)", got, err)
	}

	dataDir := t.TempDir()
	themesDir := filepath.Join(dataDir, "themes")
	if err := os.MkdirAll(filepath.Join(themesDir, "subdir.json"), 0o755); err != nil {
		t.Fatalf("mkdir themes: %v", err)
	}

	nordPath := filepath.Join(themesDir, "nord.json")
	if err := os.WriteFile(nordPath, []byte(`{
		"id": "nord_night",
		"name": "Nord Night",
		"details": "darker",
		"background": "#2E3440",
		"foreground": "#ECEFF4",
		"accent": "#88C0D0"
	}`), 0o600); err != nil {
		t.Fatalf("write nord.json: %v", err)
	}
	paperPath := filepath.Join(themesDir, "paper.json")
	if err := os.WriteFile(paperPath, []byte(`{
		"name": "Alpha Paper",
		"details": "lighter",
		"background": "#FAF8F5",
		"foreground": "#1E1E1E",
		"accent": "#0066CC",
		"blur": true
	}`), 0o600); err != nil {
		t.Fatalf("write paper.json: %v", err)
	}
	badJSONPath := filepath.Join(themesDir, "broken.json")
	if err := os.WriteFile(badJSONPath, []byte(`{not-json`), 0o600); err != nil {
		t.Fatalf("write broken.json: %v", err)
	}
	missingFieldPath := filepath.Join(themesDir, "incomplete.json")
	if err := os.WriteFile(missingFieldPath, []byte(`{"name":"Missing Accent","background":"#000000","foreground":"#FFFFFF"}`), 0o600); err != nil {
		t.Fatalf("write incomplete.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(themesDir, "README.txt"), []byte("ignore me"), 0o600); err != nil {
		t.Fatalf("write README.txt: %v", err)
	}

	discovered, err := DiscoverCustomThemes(dataDir)
	if err == nil {
		t.Fatal("expected non-nil error when malformed custom theme files are present")
	}
	if len(discovered) != 2 {
		t.Fatalf("discovered valid theme count = %d, want 2: %+v", len(discovered), discovered)
	}
	if discovered[0].ID != "alpha_paper" || discovered[0].Name != "Alpha Paper" ||
		!discovered[0].IsLight || discovered[0].Path != paperPath || len(discovered[0].Warnings) == 0 {
		t.Fatalf("discovered[0] mismatch: %+v", discovered[0])
	}
	if discovered[1].ID != "nord_night" || discovered[1].Name != "Nord Night" ||
		discovered[1].IsLight || discovered[1].Path != nordPath ||
		discovered[1].Input.Accent != RGB(0x88, 0xC0, 0xD0) {
		t.Fatalf("discovered[1] mismatch: %+v", discovered[1])
	}

	resolved, _, err := ResolveWithDataDir("nord-night", "", dataDir)
	if err != nil || resolved == nil || resolved.ID() != "nord_night" ||
		resolved.Palette().Raw.Background != RGB(0x2E, 0x34, 0x40) {
		t.Fatalf("ResolveWithDataDir(nord-night) mismatch: theme=%+v err=%v", resolved, err)
	}
	fallback, _, err := ResolveWithDataDir("nonexistent_theme", "", dataDir)
	if err != nil || fallback == nil || fallback.ID() != FallbackThemeID {
		t.Fatalf("ResolveWithDataDir unknown must fall back to %s: got %+v err=%v", FallbackThemeID, fallback, err)
	}

	if err := os.WriteFile(nordPath, []byte(`{
		"id": "nord_night",
		"name": "Nord Night v2",
		"details": "darker",
		"background": "#1E2430",
		"foreground": "#ECEFF4",
		"accent": "#81A1C1"
	}`), 0o600); err != nil {
		t.Fatalf("update nord.json: %v", err)
	}
	_ = os.Remove(badJSONPath)
	_ = os.Remove(missingFieldPath)
	_ = os.Remove(paperPath)

	reloaded, err := DiscoverCustomThemes(dataDir)
	if err != nil || len(reloaded) != 1 || reloaded[0].Name != "Nord Night v2" ||
		reloaded[0].Input.Background != RGB(0x1E, 0x24, 0x30) {
		t.Fatalf("reloaded custom themes mismatch: (%+v, %v)", reloaded, err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				items, derr := DiscoverCustomThemes(dataDir)
				if derr != nil || len(items) != 1 || items[0].ID != "nord_night" {
					t.Errorf("concurrent DiscoverCustomThemes failed: (%+v, %v)", items, derr)
				}
				if rt, _, _ := ResolveWithDataDir("nord_night", "", dataDir); rt == nil || rt.ID() != "nord_night" {
					t.Errorf("concurrent ResolveWithDataDir failed")
				}
			}
		}()
	}
	wg.Wait()
}

func TestDerivedPaletteChatCanvasAndSurfaces(t *testing.T) {
	darkPal := Derive(ThemeInput{
		ID:         CampbellThemeID,
		Background: RGB(0x0C, 0x0C, 0x0C),
		Foreground: RGB(0xEE, 0xEE, 0xEE),
		Accent:     RGB(0x3B, 0x78, 0xFF),
	})
	if got, want := darkPal.UIChatCanvas(), RGB(0x1C, 0x1C, 0x1C); got != want {
		t.Fatalf("default dark UIChatCanvas = %v, want %v", got, want)
	}
	if RelativeLuminance(darkPal.UIChatSurface()) <= RelativeLuminance(darkPal.UIChatCanvas()) {
		t.Fatalf("expected dark UIChatSurface brighter than UIChatCanvas: surf=%v canvas=%v",
			darkPal.UIChatSurface(), darkPal.UIChatCanvas())
	}
	if RelativeLuminance(darkPal.UIChatSurfaceHover()) <= RelativeLuminance(darkPal.UIChatSurface()) {
		t.Fatalf("expected dark UIChatSurfaceHover brighter than UIChatSurface: hover=%v surf=%v",
			darkPal.UIChatSurfaceHover(), darkPal.UIChatSurface())
	}

	lightPal := Derive(ThemeInput{
		ID:         LightThemeID,
		IsLight:    true,
		Background: RGB(0xFF, 0xFF, 0xFF),
		Foreground: RGB(0x11, 0x11, 0x11),
		Accent:     RGB(0x09, 0x69, 0xDA),
	})
	if got, want := lightPal.UIChatCanvas(), RGB(0xFF, 0xFF, 0xFF); got != want {
		t.Fatalf("light UIChatCanvas = %v, want %v", got, want)
	}
	if RelativeLuminance(lightPal.UIChatSurfaceHover()) >= RelativeLuminance(lightPal.UIChatCanvas()) {
		t.Fatalf("expected light UIChatSurfaceHover darker than UIChatCanvas: hover=%v canvas=%v",
			lightPal.UIChatSurfaceHover(), lightPal.UIChatCanvas())
	}

	customDark := Derive(ThemeInput{
		ID:         "nord_night",
		Background: RGB(0x2E, 0x34, 0x40),
		Foreground: RGB(0xEC, 0xEF, 0xF4),
		Accent:     RGB(0x88, 0xC0, 0xD0),
	})
	if RelativeLuminance(customDark.UIChatCanvas()) <= RelativeLuminance(customDark.Raw.Background) {
		t.Fatalf("expected custom dark UIChatCanvas slightly lifted over terminal background: canvas=%v raw=%v",
			customDark.UIChatCanvas(), customDark.Raw.Background)
	}
}
