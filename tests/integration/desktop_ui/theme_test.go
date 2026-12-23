package desktop_ui_test

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestDefaultLayoutRulerInvariants(t *testing.T) {
	r := theme.DefaultLayoutRuler()
	if r.TitleBarHeight != 42 || r.TabBarHeight != 42 || r.PanelHeaderHeight != 42 {
		t.Fatalf("expected 42px chrome/header ruler, got title=%d tab=%d panel=%d",
			r.TitleBarHeight, r.TabBarHeight, r.PanelHeaderHeight)
	}
	if r.SidebarDefaultWidth != 400 || r.SidebarMinWidth != 300 {
		t.Fatalf("expected sidebar 400/300px, got %d/%d",
			r.SidebarDefaultWidth, r.SidebarMinWidth)
	}
	if r.SplitDividerWidth != 1 {
		t.Fatalf("expected 1px split divider, got %d", r.SplitDividerWidth)
	}
	if r.WindowDefaultWidth != 1280 || r.WindowDefaultHeight != 800 {
		t.Fatalf("expected default window 1280x800, got %dx%d",
			r.WindowDefaultWidth, r.WindowDefaultHeight)
	}
	if r.WindowMinWidth != 480 || r.WindowMinHeight != 192 {
		t.Fatalf("expected min window 480x192, got %dx%d",
			r.WindowMinWidth, r.WindowMinHeight)
	}
}

func TestCodexDiffPalettesMatchUITokens(t *testing.T) {
	dark := theme.DarkDiffPalette()
	if dark.AddedLine.Hex() != "#213A2B" || dark.AddedInline.Hex() != "#2F4B3A" ||
		dark.RemovedLine.Hex() != "#4A221D" || dark.RemovedInline.Hex() != "#5E2D28" {
		t.Fatalf("dark diff palette drift: %+v", dark)
	}
	light := theme.LightDiffPalette()
	if light.AddedLine.Hex() != "#DAFBE1" || light.AddedInline.Hex() != "#ACEEBB" ||
		light.RemovedLine.Hex() != "#FFEBE9" || light.RemovedInline.Hex() != "#FFCECB" {
		t.Fatalf("light diff palette drift: %+v", light)
	}
}

func TestThemeInputEffectiveCursorFallback(t *testing.T) {
	accent := theme.RGB(0x19, 0xAA, 0xD8)
	explicit := theme.RGB(0xFF, 0xFF, 0xFF)

	inFallback := theme.ThemeInput{Accent: accent}
	if got := inFallback.EffectiveCursor(); got != accent {
		t.Fatalf("unset cursor must fall back to accent %s, got %s", accent.Hex(), got.Hex())
	}

	inExplicit := theme.ThemeInput{Accent: accent, Cursor: explicit}
	if got := inExplicit.EffectiveCursor(); got != explicit {
		t.Fatalf("explicit cursor must be preserved (%s), got %s", explicit.Hex(), got.Hex())
	}
}

func TestAnsi16ArrayOrder(t *testing.T) {
	a := theme.Ansi16{
		Normal: theme.Ansi8{Black: theme.RGB(1, 0, 0), White: theme.RGB(8, 0, 0)},
		Bright: theme.Ansi8{Black: theme.RGB(9, 0, 0), White: theme.RGB(16, 0, 0)},
	}
	arr := a.Array()
	if arr[0] != a.Normal.Black || arr[7] != a.Normal.White ||
		arr[8] != a.Bright.Black || arr[15] != a.Bright.White {
		t.Fatalf("unexpected Ansi16 array mapping: %+v", arr)
	}
}

func TestEnhanceDarkUITextLiftsDarkAndPreservesLightAndRaw(t *testing.T) {
	campbell := theme.Campbell().Palette()
	enhanced := theme.EnhanceDarkUIText(campbell)
	if enhanced.Raw.Foreground != campbell.Raw.Foreground || enhanced.Raw.Background != campbell.Raw.Background {
		t.Fatalf("EnhanceDarkUIText mutated Raw palette: got %+v", enhanced.Raw)
	}
	if theme.RelativeLuminance(theme.Blend(enhanced.Raw.Background, enhanced.TextMain)) <=
		theme.RelativeLuminance(theme.Blend(campbell.Raw.Background, campbell.TextMain)) {
		t.Fatalf("expected dark TextMain to brighten: before=%s after=%s",
			campbell.TextMain.Hex(), enhanced.TextMain.Hex())
	}
	if enhanced.TextSub.A <= campbell.TextSub.A || enhanced.TextHint.A <= campbell.TextHint.A {
		t.Fatalf("expected dark TextSub/TextHint opacity to increase: sub=%d->%d hint=%d->%d",
			campbell.TextSub.A, enhanced.TextSub.A, campbell.TextHint.A, enhanced.TextHint.A)
	}
	light := theme.Light().Palette()
	if got := theme.EnhanceDarkUIText(light); got.TextMain != light.TextMain || got.TextSub != light.TextSub {
		t.Fatalf("EnhanceDarkUIText must leave light themes unchanged")
	}
}

type uiTokensFixture struct {
	Themes struct {
		DefaultDarkID   string                         `json:"default_dark_id"`
		DefaultLightID  string                         `json:"default_light_id"`
		FallbackThemeID string                         `json:"fallback_theme_id"`
		Palettes        map[string]fixtureThemePalette `json:"palettes"`
	} `json:"themes"`
	ColorMath struct {
		OpacityToAlpha struct {
			OpaqueSamples map[string]struct {
				AlphaDec uint8  `json:"alpha_dec"`
				AlphaHex string `json:"alpha_hex"`
			} `json:"opaque_samples"`
		} `json:"opacity_to_alpha"`
	} `json:"color_math"`
	SemanticStatusColors struct {
		UIWarning struct {
			Hex string `json:"hex"`
		} `json:"ui_warning"`
		UIError struct {
			Hex string `json:"hex"`
		} `json:"ui_error"`
		UIYellow struct {
			Hex string `json:"hex"`
		} `json:"ui_yellow"`
		UIGreen struct {
			Hex string `json:"hex"`
		} `json:"ui_green"`
	} `json:"semantic_status_colors"`
	CodexDiffPalette struct {
		LuminanceThreshold float32 `json:"luminance_threshold"`
		Dark               struct {
			AddedLine     struct{ Hex string } `json:"added_line"`
			RemovedLine   struct{ Hex string } `json:"removed_line"`
			AddedInline   struct{ Hex string } `json:"added_inline"`
			RemovedInline struct{ Hex string } `json:"removed_inline"`
		} `json:"dark"`
		Light struct {
			AddedLine     struct{ Hex string } `json:"added_line"`
			RemovedLine   struct{ Hex string } `json:"removed_line"`
			AddedInline   struct{ Hex string } `json:"added_inline"`
			RemovedInline struct{ Hex string } `json:"removed_inline"`
		} `json:"light"`
	} `json:"codex_diff_palette"`
	PrecomputedGoldenVectors struct {
		Campbell fixtureCampbellGolden `json:"windows_terminal_campbell"`
		Dark     fixtureSimpleGolden   `json:"dark"`
		Light    fixtureSimpleGolden   `json:"light"`
	} `json:"precomputed_golden_vectors"`
}

type fixtureThemePalette struct {
	DisplayName     string  `json:"display_name"`
	Details         string  `json:"details"`
	Background      string  `json:"background"`
	Foreground      string  `json:"foreground"`
	Accent          string  `json:"accent"`
	Cursor          *string `json:"cursor"`
	EffectiveCursor string  `json:"effective_cursor"`
	TerminalColors  struct {
		Normal map[string]string `json:"normal"`
		Bright map[string]string `json:"bright"`
	} `json:"terminal_colors"`
}

type fixtureCampbellGolden struct {
	SurfacesAndNeutrals    map[string]string            `json:"surfaces_and_neutrals"`
	FgOverlaysRGBA         map[string]string            `json:"fg_overlays_rgba"`
	AccentTokens           map[string]string            `json:"accent_tokens"`
	ButtonsAndDimming      map[string]string            `json:"buttons_and_dimming"`
	WCAGLuminanceContrast  map[string]any               `json:"wcag_luminance_and_contrast"`
	PickedFontColors       map[string]string            `json:"picked_font_colors"`
	TextRGBA               map[string]map[string]string `json:"text_rgba"`
	DiffBadgeColors        map[string]string            `json:"diff_badge_colors"`
	AnsiBlends50           fixtureAnsiBlends50          `json:"ansi_blends_50"`
	ContrastShiftTestCases map[string]struct {
		Hex         string  `json:"hex"`
		OpacityStep uint8   `json:"opacity_step"`
		Contrast    float32 `json:"contrast"`
	} `json:"contrast_shift_test_cases"`
}

type fixtureAnsiBlends50 struct {
	Bg            map[string]string `json:"bg"`
	Fg            map[string]string `json:"fg"`
	GreenOverlay1 string            `json:"green_overlay_1"`
}

type fixtureSimpleGolden struct {
	SurfacesAndNeutrals   map[string]string `json:"surfaces_and_neutrals"`
	Buttons               map[string]string `json:"buttons"`
	WCAGLuminanceContrast map[string]any    `json:"wcag_luminance_and_contrast"`
	PickedFontColors      map[string]string `json:"picked_font_colors"`
}

func loadUITokensFixture(t *testing.T) uiTokensFixture {
	t.Helper()
	path := filepath.Join("..", "..", "..", "fixtures", "ui-reference", "ui-tokens.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var fx uiTokensFixture
	if err := json.Unmarshal(data, &fx); err != nil {
		t.Fatalf("unmarshal %s: %v", path, err)
	}
	return fx
}

func assertHex(t *testing.T, label string, got theme.RGBA, want string) {
	t.Helper()
	var gotHex string
	if len(want) == 9 {
		gotHex = got.HexRGBA()
	} else {
		gotHex = got.Hex()
	}
	if gotHex != want {
		t.Errorf("%s = %s (RGBA=%+v), want %s", label, gotHex, got, want)
	}
}

func assertFloatNear(t *testing.T, label string, got, want, tol float32) {
	t.Helper()
	if diff := float32(math.Abs(float64(got - want))); diff > tol {
		t.Errorf("%s = %.6f, want %.6f (diff %.6f > tol %.6f)", label, got, want, diff, tol)
	}
}

func fixtureFloat(t *testing.T, m map[string]any, key string) float32 {
	t.Helper()
	v, ok := m[key]
	if !ok {
		t.Fatalf("missing numeric key %q in fixture", key)
	}
	f, ok := v.(float64)
	if !ok {
		t.Fatalf("key %q is %T, want float64", key, v)
	}
	return float32(f)
}

func TestOpacityToAlphaMatchesUITokens(t *testing.T) {
	fx := loadUITokensFixture(t)
	white := theme.RGB(0xFF, 0xFF, 0xFF)
	for pctStr, want := range fx.ColorMath.OpacityToAlpha.OpaqueSamples {
		pctInt, err := strconv.Atoi(pctStr)
		if err != nil {
			t.Fatalf("parse opacity key %q: %v", pctStr, err)
		}
		got := theme.WithOpacity(white, uint8(pctInt))
		if got.A != want.AlphaDec {
			t.Errorf("WithOpacity(opaque, %d).A = %d, want %d", pctInt, got.A, want.AlphaDec)
		}
		if gotHex := got.HexRGBA()[7:9]; gotHex != want.AlphaHex {
			t.Errorf("WithOpacity(opaque, %d) hex alpha = %s, want %s", pctInt, gotHex, want.AlphaHex)
		}
	}
	if got := theme.WithOpacity(white, 150); got.A != 255 {
		t.Fatalf("WithOpacity(>100).A = %d, want 255", got.A)
	}
}

func TestBlendEdgeCasesAndFloat32CeilParity(t *testing.T) {
	base := theme.RGB(0x0C, 0x0C, 0x0C)
	fg := theme.RGB(0xCC, 0xCC, 0xCC)

	if got := theme.Blend(theme.RGBA{R: 1, G: 2, B: 3, A: 0}, fg); got != fg {
		t.Fatalf("Blend(transparent base, fg) = %+v, want %+v", got, fg)
	}
	if got := theme.Blend(base, fg); got != fg {
		t.Fatalf("Blend(base, opaque overlay) = %+v, want %+v", got, fg)
	}
	if got := theme.Blend(base, theme.RGBA{R: 255, G: 0, B: 0, A: 0}); got != base {
		t.Fatalf("Blend(base, transparent overlay) = %+v, want %+v", got, base)
	}
	translucent := theme.Blend(theme.RGBA{R: 10, G: 20, B: 30, A: 100}, theme.RGBA{R: 200, G: 210, B: 220, A: 200})
	if translucent.A != 150 {
		t.Fatalf("Blend(translucent base).A = %d, want 150", translucent.A)
	}
	assertHex(t, "campbell neutral_6 f32 ceil parity", theme.Blend(base, theme.WithOpacity(fg, 60)), "#818181")
}

func TestBuiltinPresetsMatchUITokensPalettes(t *testing.T) {
	fx := loadUITokensFixture(t)
	if theme.DefaultDarkThemeID != fx.Themes.DefaultDarkID ||
		theme.DefaultLightThemeID != fx.Themes.DefaultLightID ||
		theme.FallbackThemeID != fx.Themes.FallbackThemeID {
		t.Fatalf("theme ID constants mismatch ui-tokens.json")
	}

	cases := []struct {
		id    string
		input theme.ThemeInput
	}{
		{theme.CampbellThemeID, theme.CampbellInput()},
		{theme.DarkThemeID, theme.DarkInput()},
		{theme.LightThemeID, theme.LightInput()},
	}

	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			want, ok := fx.Themes.Palettes[tc.id]
			if !ok {
				t.Fatalf("missing palette %q in ui-tokens.json", tc.id)
			}
			if tc.input.ID != tc.id {
				t.Errorf("ID = %q, want %q", tc.input.ID, tc.id)
			}
			if tc.input.Name != want.DisplayName {
				t.Errorf("Name = %q, want %q", tc.input.Name, want.DisplayName)
			}
			wantLight := want.Details == "lighter"
			if tc.input.IsLight != wantLight {
				t.Errorf("IsLight = %v, want %v (details=%q)", tc.input.IsLight, wantLight, want.Details)
			}
			assertHex(t, "background", tc.input.Background, want.Background)
			assertHex(t, "foreground", tc.input.Foreground, want.Foreground)
			assertHex(t, "accent", tc.input.Accent, want.Accent)
			if want.Cursor == nil {
				if tc.input.Cursor.A != 0 {
					t.Errorf("Cursor = %+v, want unset (A=0)", tc.input.Cursor)
				}
			} else {
				assertHex(t, "cursor", tc.input.Cursor, *want.Cursor)
			}
			assertHex(t, "effective_cursor", tc.input.EffectiveCursor(), want.EffectiveCursor)

			checkANSI8(t, "normal", tc.input.ANSI.Normal, want.TerminalColors.Normal)
			checkANSI8(t, "bright", tc.input.ANSI.Bright, want.TerminalColors.Bright)
		})
	}
}

func checkANSI8(t *testing.T, label string, got theme.Ansi8, want map[string]string) {
	t.Helper()
	assertHex(t, label+".black", got.Black, want["black"])
	assertHex(t, label+".red", got.Red, want["red"])
	assertHex(t, label+".green", got.Green, want["green"])
	assertHex(t, label+".yellow", got.Yellow, want["yellow"])
	assertHex(t, label+".blue", got.Blue, want["blue"])
	assertHex(t, label+".magenta", got.Magenta, want["magenta"])
	assertHex(t, label+".cyan", got.Cyan, want["cyan"])
	assertHex(t, label+".white", got.White, want["white"])
}

func TestCampbellGoldenVectorsExactMatch(t *testing.T) {
	fx := loadUITokensFixture(t)
	g := fx.PrecomputedGoldenVectors.Campbell
	th := theme.Campbell()
	p := th.Palette()

	assertHex(t, "surface_1", p.Surface1, g.SurfacesAndNeutrals["surface_1"])
	assertHex(t, "surface_2", p.Surface2, g.SurfacesAndNeutrals["surface_2"])
	assertHex(t, "surface_3", p.Surface3, g.SurfacesAndNeutrals["surface_3"])
	assertHex(t, "neutral_1", p.Surface1, g.SurfacesAndNeutrals["neutral_1"])
	assertHex(t, "neutral_2", p.Surface2, g.SurfacesAndNeutrals["neutral_2"])
	assertHex(t, "neutral_3", p.Surface3, g.SurfacesAndNeutrals["neutral_3"])
	assertHex(t, "neutral_4", p.Neutral4, g.SurfacesAndNeutrals["neutral_4"])
	assertHex(t, "neutral_5", p.Neutral5, g.SurfacesAndNeutrals["neutral_5"])
	assertHex(t, "neutral_6", p.Neutral6, g.SurfacesAndNeutrals["neutral_6"])
	assertHex(t, "neutral_7", p.Neutral7, g.SurfacesAndNeutrals["neutral_7"])
	assertHex(t, "subshell_background", p.Neutral4, g.SurfacesAndNeutrals["subshell_background"])
	assertHex(t, "block_banner_background", p.Surface3, g.SurfacesAndNeutrals["block_banner_background"])
	assertHex(t, "tooltip_background", p.Neutral6, g.SurfacesAndNeutrals["tooltip_background"])
	assertHex(t, "panel_surface_1_90", p.PanelSurfaceOverlay(), g.SurfacesAndNeutrals["panel_surface_1_90"])

	for step := 1; step <= 7; step++ {
		key := "fg_overlay_" + strconv.Itoa(step)
		assertHex(t, key, p.ForegroundOverlay(step), g.FgOverlaysRGBA[key])
	}
	assertHex(t, "outline", p.Outline, g.FgOverlaysRGBA["outline"])
	assertHex(t, "inactive_pane_overlay", p.InactivePaneOverlay, g.FgOverlaysRGBA["inactive_pane_overlay"])
	assertHex(t, "split_pane_border_color", p.SplitPaneBorder, g.FgOverlaysRGBA["split_pane_border_color"])

	for step := 1; step <= 4; step++ {
		key := "accent_overlay_" + strconv.Itoa(step)
		assertHex(t, key, p.AccentOverlayStep(step), g.AccentTokens[key])
	}
	assertHex(t, "accent_overlay", p.AccentOverlay, g.AccentTokens["accent_overlay_2"])
	assertHex(t, "accent_bg", p.AccentBg(), g.AccentTokens["accent_bg"])
	assertHex(t, "accent_bg_strong", p.AccentBgStrong(), g.AccentTokens["accent_bg_strong"])
	assertHex(t, "accent_fg", p.AccentFg(), g.AccentTokens["accent_fg"])
	assertHex(t, "accent_fg_strong", p.AccentFgStrong(), g.AccentTokens["accent_fg_strong"])
	assertHex(t, "accent_hover_internal", p.AccentHoverInternal(), g.AccentTokens["accent_hover_internal"])
	assertHex(t, "accent_pressed_internal", p.AccentPressedInternal(), g.AccentTokens["accent_pressed_internal"])
	assertHex(t, "accent_faded_into_bg_65", p.AccentFadedIntoBg(), g.AccentTokens["accent_faded_into_bg_65"])

	assertHex(t, "button_hover", p.ButtonHover, g.FgOverlaysRGBA["fg_overlay_2"])
	assertHex(t, "button_active", p.ButtonActive, g.FgOverlaysRGBA["fg_overlay_4"])
	assertHex(t, "foreground_button_color", p.ForegroundButton(), g.ButtonsAndDimming["foreground_button_color"])
	assertHex(t, "foreground_button_hover_method_10",
		p.ButtonHoverOn(p.ForegroundButton()), g.ButtonsAndDimming["foreground_button_hover_method_10"])
	assertHex(t, "basic_button_hover", p.BasicButtonHover(), g.ButtonsAndDimming["basic_button_hover"])
	assertHex(t, "basic_button_hover_border", p.BasicButtonHoverBorder(), g.ButtonsAndDimming["basic_button_hover_border"])
	assertHex(t, "basic_button_click", p.BasicButtonClick(), g.ButtonsAndDimming["basic_button_click"])
	assertHex(t, "basic_button_click_border", p.BasicButtonClickBorder(), g.ButtonsAndDimming["basic_button_click_border"])
	assertHex(t, "accent_button_default", p.Raw.Accent, g.ButtonsAndDimming["accent_button_default"])
	assertHex(t, "accent_button_hover", p.AccentHover, g.ButtonsAndDimming["accent_button_hover"])
	assertHex(t, "accent_button_hover_border", p.AccentButtonHoverBorder(), g.ButtonsAndDimming["accent_button_hover_border"])
	assertHex(t, "accent_button_click", p.AccentActive, g.ButtonsAndDimming["accent_button_click"])
	assertHex(t, "accent_button_click_border", p.AccentButtonClickBorder(), g.ButtonsAndDimming["accent_button_click_border"])
	assertHex(t, "secondary_button_hover_or_click_border",
		p.SecondaryHoverOrClickBorder(), g.ButtonsAndDimming["secondary_button_hover_or_click_border"])
	assertHex(t, "unfocused_window_header_dimming",
		p.UnfocusedHeaderDim, g.ButtonsAndDimming["unfocused_window_header_dimming"])
	assertHex(t, "dark_overlay", p.DarkOverlay(), g.ButtonsAndDimming["dark_overlay"])
	assertHex(t, "keybinding_row_overlay", p.KeybindingRowOverlay(), g.ButtonsAndDimming["keybinding_row_overlay"])
	assertHex(t, "blurred_background_overlay", p.BlurredBackgroundOverlay(), g.ButtonsAndDimming["blurred_background_overlay"])

	assertHex(t, "status_warning", p.StatusWarning, fx.SemanticStatusColors.UIWarning.Hex)
	assertHex(t, "status_error", p.StatusError, fx.SemanticStatusColors.UIError.Hex)
	assertHex(t, "status_yellow", p.StatusYellow, fx.SemanticStatusColors.UIYellow.Hex)
	assertHex(t, "status_green", p.StatusGreen, fx.SemanticStatusColors.UIGreen.Hex)
	assertHex(t, "text_selection", p.TextSelection, "#76A7FA66")

	wc := g.WCAGLuminanceContrast
	assertFloatNear(t, "luminance_background", theme.RelativeLuminance(p.Raw.Background), fixtureFloat(t, wc, "luminance_background"), 1e-5)
	assertFloatNear(t, "luminance_foreground", theme.RelativeLuminance(p.Raw.Foreground), fixtureFloat(t, wc, "luminance_foreground"), 1e-5)
	assertFloatNear(t, "luminance_accent", theme.RelativeLuminance(p.Raw.Accent), fixtureFloat(t, wc, "luminance_accent"), 1e-5)
	assertFloatNear(t, "contrast_bg_vs_fg", theme.ContrastRatio(p.Raw.Background, p.Raw.Foreground), fixtureFloat(t, wc, "contrast_bg_vs_fg"), 1e-3)
	assertFloatNear(
		t, "contrast_surface_1_vs_fg",
		theme.ContrastRatio(p.Surface1, p.Raw.Foreground),
		fixtureFloat(t, wc, "contrast_surface_1_vs_fg"), 1e-3,
	)
	assertFloatNear(
		t, "contrast_surface_2_vs_fg",
		theme.ContrastRatio(p.Surface2, p.Raw.Foreground),
		fixtureFloat(t, wc, "contrast_surface_2_vs_fg"), 1e-3,
	)
	assertFloatNear(
		t, "contrast_surface_3_vs_fg",
		theme.ContrastRatio(p.Surface3, p.Raw.Foreground),
		fixtureFloat(t, wc, "contrast_surface_3_vs_fg"), 1e-3,
	)
	assertFloatNear(
		t, "contrast_accent_vs_bg",
		theme.ContrastRatio(p.Raw.Accent, p.Raw.Background),
		fixtureFloat(t, wc, "contrast_accent_vs_bg"), 1e-3,
	)
	assertFloatNear(
		t, "contrast_accent_vs_fg",
		theme.ContrastRatio(p.Raw.Accent, p.Raw.Foreground),
		fixtureFloat(t, wc, "contrast_accent_vs_fg"), 1e-3,
	)
	assertFloatNear(
		t, "contrast_accent_vs_black",
		theme.ContrastRatio(p.Raw.Accent, theme.RGB(0, 0, 0)),
		fixtureFloat(t, wc, "contrast_accent_vs_black"), 1e-3,
	)
	assertFloatNear(
		t, "contrast_accent_vs_white",
		theme.ContrastRatio(p.Raw.Accent, theme.RGB(255, 255, 255)),
		fixtureFloat(t, wc, "contrast_accent_vs_white"), 1e-3,
	)

	pickOn := func(surface theme.RGBA) theme.RGBA {
		return theme.PickBestForegroundColor(surface, p.Raw.Background, p.Raw.Foreground, theme.MinContrastText)
	}
	assertHex(t, "on_background", pickOn(p.Raw.Background), g.PickedFontColors["on_background"])
	assertHex(t, "on_surface_1", pickOn(p.Surface1), g.PickedFontColors["on_surface_1"])
	assertHex(t, "on_surface_2", pickOn(p.Surface2), g.PickedFontColors["on_surface_2"])
	assertHex(t, "on_surface_3", pickOn(p.Surface3), g.PickedFontColors["on_surface_3"])
	assertHex(t, "on_accent", p.AccentText, g.PickedFontColors["on_accent"])

	assertHex(t, "text_main", p.TextMain, g.TextRGBA["on_background"]["main_90"])
	assertHex(t, "text_sub", p.TextSub, g.TextRGBA["on_background"]["sub_60"])
	assertHex(t, "text_hint", p.TextHint, g.TextRGBA["on_background"]["hint_40"])
	assertHex(t, "text_disabled", p.TextDisabled, g.TextRGBA["on_background"]["disabled_20_ade_spec"])

	assertHex(t, "on_surface_2.main", th.TextOn(p.Surface2, theme.TextTierMain), g.TextRGBA["on_surface_2"]["active_ui_text_main_90"])
	assertHex(t, "on_surface_2.sub", th.TextOn(p.Surface2, theme.TextTierSub), g.TextRGBA["on_surface_2"]["nonactive_ui_text_sub_60"])
	assertHex(t, "on_surface_2.hint", th.TextOn(p.Surface2, theme.TextTierHint), g.TextRGBA["on_surface_2"]["hint_40"])
	assertHex(t, "on_surface_2.disabled", th.TextOn(p.Surface2, theme.TextTierDisabled), g.TextRGBA["on_surface_2"]["disabled_20_ade_spec"])
	assertHex(t, "on_accent.main", th.TextOn(p.Raw.Accent, theme.TextTierMain), g.TextRGBA["on_accent"]["active_highlighted_text_main_90"])
	assertHex(t, "on_accent.sub", th.TextOn(p.Raw.Accent, theme.TextTierSub), g.TextRGBA["on_accent"]["sub_60"])

	addBadge, remBadge, repBadge := p.DiffBadgeColors()
	assertHex(t, "diff_badge.add", addBadge, g.DiffBadgeColors["add"])
	assertHex(t, "diff_badge.remove", remBadge, g.DiffBadgeColors["remove"])
	assertHex(t, "diff_badge.replace", repBadge, g.DiffBadgeColors["replace"])
	assertHex(t, "diff.added_line", p.Diff.AddedLine, fx.CodexDiffPalette.Dark.AddedLine.Hex)
	assertHex(t, "diff.added_inline", p.Diff.AddedInline, fx.CodexDiffPalette.Dark.AddedInline.Hex)
	assertHex(t, "diff.removed_line", p.Diff.RemovedLine, fx.CodexDiffPalette.Dark.RemovedLine.Hex)
	assertHex(t, "diff.removed_inline", p.Diff.RemovedInline, fx.CodexDiffPalette.Dark.RemovedInline.Hex)

	ansiSlots := []struct {
		name string
		col  theme.RGBA
	}{
		{"black", p.Raw.ANSI.Normal.Black},
		{"red", p.Raw.ANSI.Normal.Red},
		{"green", p.Raw.ANSI.Normal.Green},
		{"yellow", p.Raw.ANSI.Normal.Yellow},
		{"blue", p.Raw.ANSI.Normal.Blue},
		{"magenta", p.Raw.ANSI.Normal.Magenta},
		{"cyan", p.Raw.ANSI.Normal.Cyan},
		{"white", p.Raw.ANSI.Normal.White},
	}
	for _, slot := range ansiSlots {
		assertHex(t, "ansi_bg."+slot.name, p.AnsiBg(slot.col), g.AnsiBlends50.Bg[slot.name])
		assertHex(t, "ansi_fg."+slot.name, p.AnsiFg(slot.col), g.AnsiBlends50.Fg[slot.name])
	}
	assertHex(t, "green_overlay_1", p.GreenOverlay1(), g.AnsiBlends50.GreenOverlay1)

	shiftCases := []struct {
		key         string
		fg, bg      theme.RGBA
		minContrast float32
	}{
		{"fg_333333_on_0C0C0C_text_4_5", theme.RGB(0x33, 0x33, 0x33), theme.RGB(0x0C, 0x0C, 0x0C), theme.MinContrastText},
		{"fg_333333_on_0C0C0C_nontext_3_0", theme.RGB(0x33, 0x33, 0x33), theme.RGB(0x0C, 0x0C, 0x0C), theme.MinContrastNonText},
		{"fg_AAAAAA_on_FFFFFF_nontext_3_0", theme.RGB(0xAA, 0xAA, 0xAA), theme.RGB(0xFF, 0xFF, 0xFF), theme.MinContrastNonText},
	}
	for _, sc := range shiftCases {
		want := g.ContrastShiftTestCases[sc.key]
		gotCol, gotStep := theme.ContrastShift(sc.fg, sc.bg, sc.minContrast)
		assertHex(t, sc.key+".hex", gotCol, want.Hex)
		if gotStep != want.OpacityStep {
			t.Errorf("%s opacity_step = %d, want %d", sc.key, gotStep, want.OpacityStep)
		}
		assertFloatNear(t, sc.key+".contrast", theme.ContrastRatio(gotCol, sc.bg), want.Contrast, 1e-3)
		if viaHelper := theme.ForegroundColorWithMinimumContrast(sc.fg, sc.bg, sc.minContrast); viaHelper != gotCol {
			t.Errorf("%s helper mismatch: %+v vs %+v", sc.key, viaHelper, gotCol)
		}
	}
}

func TestDarkAndLightGoldenVectorsExactMatch(t *testing.T) {
	fx := loadUITokensFixture(t)

	cases := []struct {
		name      string
		th        *theme.ResolvedTheme
		golden    fixtureSimpleGolden
		wantLight bool
	}{
		{"dark", theme.Dark(), fx.PrecomputedGoldenVectors.Dark, false},
		{"light", theme.Light(), fx.PrecomputedGoldenVectors.Light, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.th.Palette()
			g := tc.golden

			assertHex(t, "surface_1", p.Surface1, g.SurfacesAndNeutrals["surface_1"])
			assertHex(t, "surface_2", p.Surface2, g.SurfacesAndNeutrals["surface_2"])
			assertHex(t, "surface_3", p.Surface3, g.SurfacesAndNeutrals["surface_3"])
			assertHex(t, "neutral_4", p.Neutral4, g.SurfacesAndNeutrals["neutral_4"])
			assertHex(t, "neutral_5", p.Neutral5, g.SurfacesAndNeutrals["neutral_5"])
			assertHex(t, "neutral_6", p.Neutral6, g.SurfacesAndNeutrals["neutral_6"])
			assertHex(t, "neutral_7", p.Neutral7, g.SurfacesAndNeutrals["neutral_7"])

			assertHex(t, "foreground_button_color", p.ForegroundButton(), g.Buttons["foreground_button_color"])
			assertHex(t, "basic_button_hover", p.BasicButtonHover(), g.Buttons["basic_button_hover"])
			assertHex(t, "basic_button_click", p.BasicButtonClick(), g.Buttons["basic_button_click"])
			assertHex(t, "accent_button_hover", p.AccentHover, g.Buttons["accent_button_hover"])
			assertHex(t, "accent_button_click", p.AccentActive, g.Buttons["accent_button_click"])

			wc := g.WCAGLuminanceContrast
			assertFloatNear(t, "luminance_background", theme.RelativeLuminance(p.Raw.Background), fixtureFloat(t, wc, "luminance_background"), 1e-5)
			assertFloatNear(t, "luminance_foreground", theme.RelativeLuminance(p.Raw.Foreground), fixtureFloat(t, wc, "luminance_foreground"), 1e-5)
			assertFloatNear(t, "luminance_accent", theme.RelativeLuminance(p.Raw.Accent), fixtureFloat(t, wc, "luminance_accent"), 1e-5)
			assertFloatNear(
				t, "contrast_bg_vs_fg",
				theme.ContrastRatio(p.Raw.Background, p.Raw.Foreground),
				fixtureFloat(t, wc, "contrast_bg_vs_fg"), 1e-3,
			)
			if _, has := wc["contrast_accent_vs_bg"]; has {
				assertFloatNear(
					t, "contrast_accent_vs_bg",
					theme.ContrastRatio(p.Raw.Accent, p.Raw.Background),
					fixtureFloat(t, wc, "contrast_accent_vs_bg"), 1e-3,
				)
			}
			if _, has := wc["contrast_accent_vs_fg"]; has {
				assertFloatNear(
					t, "contrast_accent_vs_fg",
					theme.ContrastRatio(p.Raw.Accent, p.Raw.Foreground),
					fixtureFloat(t, wc, "contrast_accent_vs_fg"), 1e-3,
				)
			}

			pickOn := func(surface theme.RGBA) theme.RGBA {
				return theme.PickBestForegroundColor(surface, p.Raw.Background, p.Raw.Foreground, theme.MinContrastText)
			}
			assertHex(t, "on_background", pickOn(p.Raw.Background), g.PickedFontColors["on_background"])
			assertHex(t, "on_surface_2", pickOn(p.Surface2), g.PickedFontColors["on_surface_2"])
			assertHex(t, "on_accent", p.AccentText, g.PickedFontColors["on_accent"])

			if tc.wantLight {
				assertHex(t, "diff.added_line", p.Diff.AddedLine, fx.CodexDiffPalette.Light.AddedLine.Hex)
				assertHex(t, "diff.added_inline", p.Diff.AddedInline, fx.CodexDiffPalette.Light.AddedInline.Hex)
				assertHex(t, "diff.removed_line", p.Diff.RemovedLine, fx.CodexDiffPalette.Light.RemovedLine.Hex)
				assertHex(t, "diff.removed_inline", p.Diff.RemovedInline, fx.CodexDiffPalette.Light.RemovedInline.Hex)
			} else {
				assertHex(t, "diff.added_line", p.Diff.AddedLine, fx.CodexDiffPalette.Dark.AddedLine.Hex)
				assertHex(t, "diff.added_inline", p.Diff.AddedInline, fx.CodexDiffPalette.Dark.AddedInline.Hex)
				assertHex(t, "diff.removed_line", p.Diff.RemovedLine, fx.CodexDiffPalette.Dark.RemovedLine.Hex)
				assertHex(t, "diff.removed_inline", p.Diff.RemovedInline, fx.CodexDiffPalette.Dark.RemovedInline.Hex)
			}
		})
	}
}

func TestCodexDiffLuminanceThresholdAndFallbacks(t *testing.T) {
	below := theme.RGB(0xBB, 0xBB, 0xBB)
	above := theme.RGB(0xBC, 0xBC, 0xBC)
	if theme.RelativeLuminance(below) > theme.DiffLightLuminanceThreshold {
		t.Fatalf("expected #BBBBBB luminance <= 0.5, got %.6f", theme.RelativeLuminance(below))
	}
	if theme.RelativeLuminance(above) <= theme.DiffLightLuminanceThreshold {
		t.Fatalf("expected #BCBCBC luminance > 0.5, got %.6f", theme.RelativeLuminance(above))
	}
	if got := theme.SelectDiffPalette(below); got != theme.DarkDiffPalette() {
		t.Fatalf("SelectDiffPalette(#BBBBBB) = %+v, want DarkDiffPalette", got)
	}
	if got := theme.SelectDiffPalette(above); got != theme.LightDiffPalette() {
		t.Fatalf("SelectDiffPalette(#BCBCBC) = %+v, want LightDiffPalette", got)
	}

	midGray := theme.RGB(0x76, 0x76, 0x76)
	lowContrastA := theme.RGB(0x70, 0x70, 0x70)
	lowContrastB := theme.RGB(0x80, 0x80, 0x80)
	picked := theme.PickBestForegroundColor(midGray, lowContrastA, lowContrastB, theme.MinContrastText)
	if picked != theme.RGB(0x00, 0x00, 0x00) && picked != theme.RGB(0xFF, 0xFF, 0xFF) {
		t.Fatalf("expected black/white fallback, got %s", picked.Hex())
	}

	if got := theme.Darken(theme.RGB(100, 100, 100)); got != theme.RGB(48, 48, 48) {
		t.Fatalf("Darken(100) = %+v, want #303030", got)
	}
	if got := theme.Lighten(theme.RGB(100, 100, 100)); got != theme.RGB(178, 178, 178) {
		t.Fatalf("Lighten(100) = %+v, want #B2B2B2", got)
	}
	fadedLight := theme.FadeIntoBackground(theme.RGB(0x00, 0xC2, 0xFF), theme.RGB(0xFF, 0xFF, 0xFF))
	wantFadedLight := theme.Blend(theme.RGB(0x00, 0xC2, 0xFF), theme.WithOpacity(theme.RGB(0xFF, 0xFF, 0xFF), 85))
	if fadedLight != wantFadedLight {
		t.Fatalf("FadeIntoBackground(light) = %s, want %s", fadedLight.Hex(), wantFadedLight.Hex())
	}
}

func TestBuiltinLookupAndResolveFallback(t *testing.T) {
	if len(theme.Builtins()) != 3 || len(theme.BuiltinIDs()) != 3 {
		t.Fatalf("expected 3 built-in themes, got %d/%d", len(theme.Builtins()), len(theme.BuiltinIDs()))
	}
	if def := theme.Default(); def.ID() != theme.DefaultDarkThemeID || def.IsLight() || def.Ruler() != theme.DefaultLayoutRuler() {
		t.Fatalf("unexpected Default() theme: id=%q light=%v", def.ID(), def.IsLight())
	}
	if d := theme.DefaultDeriver().Derive(theme.CampbellInput()); d != theme.Campbell().Palette() {
		t.Fatalf("DefaultDeriver().Derive mismatch")
	}

	cases := []struct {
		query  string
		wantID string
		wantOK bool
	}{
		{"windows_terminal_campbell", theme.CampbellThemeID, true},
		{"Windows-Terminal-Campbell", theme.CampbellThemeID, true},
		{"campbell", theme.CampbellThemeID, true},
		{"DARK", theme.DarkThemeID, true},
		{" light ", theme.LightThemeID, true},
		{"unknown_custom", theme.CampbellThemeID, false},
		{"", theme.CampbellThemeID, false},
	}
	for _, tc := range cases {
		in, ok := theme.LookupBuiltin(tc.query)
		if ok != tc.wantOK {
			t.Errorf("LookupBuiltin(%q) ok = %v, want %v", tc.query, ok, tc.wantOK)
		}
		if ok && in.ID != tc.wantID {
			t.Errorf("LookupBuiltin(%q).ID = %q, want %q", tc.query, in.ID, tc.wantID)
		}
		resolved := theme.ResolveBuiltin(tc.query)
		if resolved.ID() != tc.wantID {
			t.Errorf("ResolveBuiltin(%q).ID() = %q, want %q", tc.query, resolved.ID(), tc.wantID)
		}
	}
}

func TestImportTheme020YAMLAndJSON(t *testing.T) {
	const yamlWithUnsupported = `
# NeoWarp 0.2.0 custom theme with unsupported visual keys
name: "Solar Solid"
details: darker
background: '#0C0C0C' # inline comment after quoted hex
foreground: #CCCCCC # unquoted hex with trailing comment
accent: '#3B78FF'
cursor: null
blur: true
window_opacity: 85
background_image:
  path: "D:/wallpapers/nebula.png"
  opacity: 40
terminal_colors:
  normal:
    black: '#0C0C0C'
    red: '#C50F1F'
    green: '#13A10E'
    yellow: '#C19C00'
    blue: '#0037DA'
    magenta: '#881798'
    cyan: '#3A96DD'
    white: '#CCCCCC'
  bright:
    black: '#767676'
    red: '#E74856'
    green: '#16C60C'
    yellow: '#F9F1A5'
    blue: '#3B78FF'
    magenta: '#B4009E'
    cyan: '#61D6D6'
    white: '#F2F2F2'
`
	res, err := theme.ImportTheme([]byte(yamlWithUnsupported), "solar_solid.yaml")
	if err != nil {
		t.Fatalf("ImportTheme(yaml) failed: %v", err)
	}
	if res.Input.Name != "Solar Solid" || res.Input.ID != "solar_solid" || res.Input.IsLight {
		t.Fatalf("unexpected metadata: %+v", res.Input)
	}
	if res.Input.Cursor.A != 0 || res.Input.EffectiveCursor() != theme.RGB(0x3B, 0x78, 0xFF) {
		t.Fatalf("expected null cursor to fall back to accent, got cursor=%+v eff=%s",
			res.Input.Cursor, res.Input.EffectiveCursor().Hex())
	}
	assertHex(t, "imported surface_1", res.Palette.Surface1, "#151515")
	assertHex(t, "imported secondary border", res.Palette.SecondaryHoverOrClickBorder(), "#383838")

	joinedWarn := strings.Join(res.Warnings, "\n")
	for _, expectedKey := range []string{"background_image", "blur", "window_opacity"} {
		if !strings.Contains(joinedWarn, expectedKey) {
			t.Errorf("expected warning mentioning %q, got warnings: %v", expectedKey, res.Warnings)
		}
	}

	const jsonTheme = `{
		"display_name": "Paper Light",
		"is_light": true,
		"background": "#FFFFFF",
		"foreground": "#111111",
		"accent": {"left": "#00C2FF", "right": "#0077FF"},
		"vibrancy": "mica",
		"ansi": {
			"normal": {
				"black": "#212121", "red": "#C30771", "green": "#10A778", "yellow": "#A89C14",
				"blue": "#008EC4", "magenta": "#523C79", "cyan": "#20A5BA", "white": "#E0E0E0"
			},
			"bright": {
				"black": "#212121", "red": "#FB007A", "green": "#5FD7AF", "yellow": "#F3E430",
				"blue": "#20BBFC", "magenta": "#6855DE", "cyan": "#4FB8CC", "white": "#F1F1F1"
			}
		}
	}`
	jsonRes, err := theme.ImportTheme([]byte(jsonTheme), "paper.json")
	if err != nil {
		t.Fatalf("ImportTheme(json) failed: %v", err)
	}
	if !jsonRes.Input.IsLight || jsonRes.Input.Name != "Paper Light" {
		t.Fatalf("unexpected json metadata: %+v", jsonRes.Input)
	}
	assertHex(t, "json simplified gradient accent", jsonRes.Input.Accent, "#00C2FF")
	assertHex(t, "json light surface_2", jsonRes.Palette.Surface2, "#E7E7E7")
	if jsonRes.Palette.Diff != theme.LightDiffPalette() {
		t.Fatalf("expected light diff palette for Paper Light")
	}
	jsonWarns := strings.Join(jsonRes.Warnings, "\n")
	if !strings.Contains(jsonWarns, "vibrancy") || !strings.Contains(jsonWarns, "gradient") {
		t.Errorf("expected vibrancy and gradient warnings, got %v", jsonRes.Warnings)
	}

	tmpFile := filepath.Join(t.TempDir(), "custom_campbell.yaml")
	if err := os.WriteFile(tmpFile, []byte(yamlWithUnsupported), 0o600); err != nil {
		t.Fatalf("write temp theme: %v", err)
	}
	fileRes, err := theme.ImportThemeFile(tmpFile)
	if err != nil {
		t.Fatalf("ImportThemeFile failed: %v", err)
	}
	assertHex(t, "file imported surface_3", fileRes.Palette.Surface3, "#282828")
}

func TestImportThemeRejectsInvalidOrMissingInputs(t *testing.T) {
	if _, err := theme.ImportThemeFile(""); !errors.Is(err, theme.ErrInvalidTheme) {
		t.Fatalf("empty path error = %v, want ErrInvalidTheme", err)
	}
	if _, err := theme.ImportThemeFile(filepath.Join(t.TempDir(), "does-not-exist.yaml")); !errors.Is(err, theme.ErrInvalidTheme) {
		t.Fatalf("missing file error = %v, want ErrInvalidTheme", err)
	}

	invalidCases := []struct {
		name string
		raw  string
	}{
		{"empty document", "   \n\t  "},
		{"malformed json", `{"background": "#000000"`},
		{"json non-object", `["#000000"]`},
		{"missing background", `{"foreground": "#CCCCCC", "accent": "#3B78FF"}`},
		{"missing foreground", `{"background": "#0C0C0C", "accent": "#3B78FF"}`},
		{"missing accent", `{"background": "#0C0C0C", "foreground": "#CCCCCC"}`},
		{"invalid hex without hash", `{"background": "0C0C0C", "foreground": "#CCCCCC", "accent": "#3B78FF"}`},
		{"invalid hex digits", `{"background": "#ZZZZZZ", "foreground": "#CCCCCC", "accent": "#3B78FF"}`},
		{"transparent background", `{"background": "#0C0C0C00", "foreground": "#CCCCCC", "accent": "#3B78FF"}`},
		{"invalid details value", `{"background": "#0C0C0C", "foreground": "#CCCCCC", "accent": "#3B78FF", "details": "neon"}`},
		{"invalid ansi slot", `{"background": "#0C0C0C", "foreground": "#CCCCCC", "accent": "#3B78FF", "terminal_colors": {"normal": {"red": "not-hex"}}}`},
		{"yaml line without colon", "background '#0C0C0C'\nforeground: '#CCCCCC'\naccent: '#3B78FF'\n"},
		{"yaml tab indentation", "terminal_colors:\n\tnormal:\n\t\tred: '#FF0000'\n"},
		{"yaml unterminated quote", "background: '#0C0C0C\nforeground: '#CCCCCC'\naccent: '#3B78FF'\n"},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := theme.ImportTheme([]byte(tc.raw), tc.name+".yaml"); !errors.Is(err, theme.ErrInvalidTheme) {
				t.Fatalf("ImportTheme(%s) err = %v, want ErrInvalidTheme", tc.name, err)
			}
		})
	}
}

func TestMyGoAdapterSynchronizesUIAndTerminalThemes(t *testing.T) {
	for a := 0; a <= 255; a++ {
		src := theme.RGBA{R: 0x3B, G: 0x78, B: 0xFF, A: uint8(a)}
		got := theme.ToStyleColor(src)
		if got.R != src.R || got.G != src.G || got.B != src.B || got.A != src.A {
			t.Fatalf("ToStyleColor(alpha=%d) = %+v, want %+v", a, got, src)
		}
	}

	for _, in := range theme.Builtins() {
		t.Run(in.ID, func(t *testing.T) {
			p := theme.Derive(in)
			ut := theme.ToUITheme(p)
			tt := theme.ToTerminalTheme(p)
			et := theme.ToEditorTheme(p, ut)

			if ut.Background != tt.Background || ut.Background != et.Background {
				t.Fatalf("background drift: ui=%+v term=%+v editor=%+v",
					ut.Background, tt.Background, et.Background)
			}
			if ut.Dark != !in.IsLight {
				t.Errorf("ut.Dark = %v, want %v", ut.Dark, !in.IsLight)
			}
			if ut.Surface != theme.ToStyleColor(p.Surface1) ||
				ut.SurfaceHover != theme.ToStyleColor(p.Surface2) ||
				ut.SurfacePressed != theme.ToStyleColor(p.Surface3) {
				t.Errorf("surface ramp mismatch in ui.Theme")
			}
			if ut.Border != theme.ToStyleColor(p.Outline) || ut.BorderStrong != theme.ToStyleColor(p.SplitPaneBorder) {
				t.Errorf("border tokens mismatch in ui.Theme")
			}
			if ut.Text != theme.ToStyleColor(p.TextMain) || ut.TextMuted != theme.ToStyleColor(p.TextSub) {
				t.Errorf("text tokens mismatch in ui.Theme")
			}
			if ut.Accent != theme.ToStyleColor(p.Raw.Accent) ||
				ut.AccentHover != theme.ToStyleColor(p.AccentHover) ||
				ut.AccentPressed != theme.ToStyleColor(p.AccentActive) ||
				ut.AccentText != theme.ToStyleColor(p.AccentText) {
				t.Errorf("accent tokens mismatch in ui.Theme")
			}
			if ut.Danger != theme.ToStyleColor(p.StatusError) ||
				ut.Warning != theme.ToStyleColor(p.StatusWarning) ||
				ut.Success != theme.ToStyleColor(p.StatusGreen) {
				t.Errorf("status colors mismatch in ui.Theme")
			}
			if ut.Radius != float32(theme.DefaultLayoutRuler().ControlRadius) {
				t.Errorf("ut.Radius = %v, want %d", ut.Radius, theme.DefaultLayoutRuler().ControlRadius)
			}

			if tt.Foreground != theme.ToStyleColor(in.Foreground) {
				t.Errorf("terminal foreground = %+v, want %+v", tt.Foreground, in.Foreground)
			}
			if tt.Cursor != theme.ToStyleColor(in.EffectiveCursor()) {
				t.Errorf("terminal cursor = %+v, want %+v", tt.Cursor, in.EffectiveCursor())
			}
			if tt.Selection != theme.ToStyleColor(p.TextSelection) {
				t.Errorf("terminal selection = %+v, want %+v", tt.Selection, p.TextSelection)
			}
			wantANSI := in.ANSI.Array()
			for i := range wantANSI {
				if tt.Palette[i] != theme.ToStyleColor(wantANSI[i]) {
					t.Errorf("terminal ANSI[%d] = %+v, want %+v", i, tt.Palette[i], wantANSI[i])
				}
			}

			tester := ui.NewTester(func() {
				ui.Themed(ut).Style(
					style.Width(style.Fill),
					style.Height(style.Fill),
					style.Background(style.Palette.Background),
				).Children(func() {
					ui.Text("NeoWarp").Style(style.TextColor(style.Palette.Text))
				})
			}, 160, 48)
			img := tester.Image()
			bgPix := img.RGBAAt(2, 2)
			if bgPix.R != in.Background.R || bgPix.G != in.Background.G || bgPix.B != in.Background.B {
				t.Errorf("rendered background pixel = %+v, want RGB(%d,%d,%d)",
					bgPix, in.Background.R, in.Background.G, in.Background.B)
			}
		})
	}
}
