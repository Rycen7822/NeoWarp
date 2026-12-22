package theme

import "testing"

func TestDefaultLayoutRulerInvariants(t *testing.T) {
	r := DefaultLayoutRuler()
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
	dark := DarkDiffPalette()
	if dark.AddedLine.Hex() != "#213A2B" || dark.AddedInline.Hex() != "#2F4B3A" ||
		dark.RemovedLine.Hex() != "#4A221D" || dark.RemovedInline.Hex() != "#5E2D28" {
		t.Fatalf("dark diff palette drift: %+v", dark)
	}
	light := LightDiffPalette()
	if light.AddedLine.Hex() != "#DAFBE1" || light.AddedInline.Hex() != "#ACEEBB" ||
		light.RemovedLine.Hex() != "#FFEBE9" || light.RemovedInline.Hex() != "#FFCECB" {
		t.Fatalf("light diff palette drift: %+v", light)
	}
}

func TestThemeInputEffectiveCursorFallback(t *testing.T) {
	accent := RGB(0x19, 0xAA, 0xD8)
	explicit := RGB(0xFF, 0xFF, 0xFF)

	inFallback := ThemeInput{Accent: accent}
	if got := inFallback.EffectiveCursor(); got != accent {
		t.Fatalf("unset cursor must fall back to accent %s, got %s", accent.Hex(), got.Hex())
	}

	inExplicit := ThemeInput{Accent: accent, Cursor: explicit}
	if got := inExplicit.EffectiveCursor(); got != explicit {
		t.Fatalf("explicit cursor must be preserved (%s), got %s", explicit.Hex(), got.Hex())
	}
}

func TestAnsi16ArrayOrder(t *testing.T) {
	a := Ansi16{
		Normal: Ansi8{Black: RGB(1, 0, 0), White: RGB(8, 0, 0)},
		Bright: Ansi8{Black: RGB(9, 0, 0), White: RGB(16, 0, 0)},
	}
	arr := a.Array()
	if arr[0] != a.Normal.Black || arr[7] != a.Normal.White ||
		arr[8] != a.Bright.Black || arr[15] != a.Bright.White {
		t.Fatalf("unexpected Ansi16 array mapping: %+v", arr)
	}
}

func TestEnhanceDarkUITextLiftsDarkAndPreservesLightAndRaw(t *testing.T) {
	campbell := Campbell().Palette()
	enhanced := EnhanceDarkUIText(campbell)
	if enhanced.Raw.Foreground != campbell.Raw.Foreground || enhanced.Raw.Background != campbell.Raw.Background {
		t.Fatalf("EnhanceDarkUIText mutated Raw palette: got %+v", enhanced.Raw)
	}
	if RelativeLuminance(Blend(enhanced.Raw.Background, enhanced.TextMain)) <=
		RelativeLuminance(Blend(campbell.Raw.Background, campbell.TextMain)) {
		t.Fatalf("expected dark TextMain to brighten: before=%s after=%s",
			campbell.TextMain.Hex(), enhanced.TextMain.Hex())
	}
	if enhanced.TextSub.A <= campbell.TextSub.A || enhanced.TextHint.A <= campbell.TextHint.A {
		t.Fatalf("expected dark TextSub/TextHint opacity to increase: sub=%d->%d hint=%d->%d",
			campbell.TextSub.A, enhanced.TextSub.A, campbell.TextHint.A, enhanced.TextHint.A)
	}
	light := Light().Palette()
	if got := EnhanceDarkUIText(light); got.TextMain != light.TextMain || got.TextSub != light.TextSub {
		t.Fatalf("EnhanceDarkUIText must leave light themes unchanged")
	}
}
