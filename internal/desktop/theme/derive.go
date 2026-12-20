package theme

import "math"

const (
	// MinContrastText is the WCAG 2.0 AA minimum contrast ratio for normal text.
	MinContrastText float32 = 4.5
	// MinContrastNonText is the WCAG 2.0 minimum contrast ratio for UI graphics.
	MinContrastNonText float32 = 3.0

	// DiffLightLuminanceThreshold selects light vs dark Codex CLI diff palettes.
	DiffLightLuminanceThreshold float32 = 0.5

	// FadeLightBackgroundLuminanceThreshold selects light vs dark fade strength.
	FadeLightBackgroundLuminanceThreshold float32 = 0.2
	fadeLightBackgroundOpacityPct         uint8   = 85
	fadeDarkBackgroundOpacityPct          uint8   = 65

	statusWarningR, statusWarningG, statusWarningB uint8 = 0xC2, 0x80, 0x00
	statusErrorR, statusErrorG, statusErrorB       uint8 = 0xBC, 0x36, 0x2A
	statusYellowR, statusYellowG, statusYellowB    uint8 = 0xE5, 0xA0, 0x1A
	statusGreenR, statusGreenG, statusGreenB       uint8 = 0x1C, 0xA0, 0x5A

	textSelectionR, textSelectionG, textSelectionB, textSelectionA uint8 = 0x76, 0xA7, 0xFA, 0x66
)

var (
	colorBlack = RGB(0x00, 0x00, 0x00)
	colorWhite = RGB(0xFF, 0xFF, 0xFF)
)

// Semantic status and fixed overlay constants from ui-tokens.json.
var (
	StatusWarningColor = RGB(statusWarningR, statusWarningG, statusWarningB)
	StatusErrorColor   = RGB(statusErrorR, statusErrorG, statusErrorB)
	StatusYellowColor  = RGB(statusYellowR, statusYellowG, statusYellowB)
	StatusGreenColor   = RGB(statusGreenR, statusGreenG, statusGreenB)
	FillSuccessColor   = RGB(0x00, 0x8E, 0x41)
	TextSelectionColor = RGBA{R: textSelectionR, G: textSelectionG, B: textSelectionB, A: textSelectionA}
)

// WithOpacity scales c.A by opacityPct (clamped to 0..100) using exact
// IEEE-754 float32 arithmetic with truncation toward zero, matching
// fixtures/ui-reference/ui-tokens.json opacity_to_alpha.
func WithOpacity(c RGBA, opacityPct uint8) RGBA {
	if opacityPct > 100 {
		opacityPct = 100
	}
	factor := float32(opacityPct) / float32(100.0)
	c.A = uint8(float32(c.A) * factor)
	return c
}

// Blend composites overlay over base using the exact IEEE-754 float32 formula
// verified in fixtures/ui-reference/ui-tokens.json (alpha_blend).
func Blend(base, overlay RGBA) RGBA {
	if base.A == 0 || overlay.A == 255 {
		return overlay
	}
	if overlay.A == 0 {
		return base
	}
	var outA uint8
	if base.A == 255 {
		outA = 255
	} else {
		outA = uint8((float32(base.A) + float32(overlay.A)) / float32(2.0))
	}
	scaledPct := (float32(overlay.A) / float32(255.0)) * float32(100.0)
	ratio := float32(math.Ceil(float64(scaledPct))) / float32(100.0)
	return RGBA{
		R: blendChannel(base.R, overlay.R, ratio),
		G: blendChannel(base.G, overlay.G, ratio),
		B: blendChannel(base.B, overlay.B, ratio),
		A: outA,
	}
}

func blendChannel(baseCh, overlayCh uint8, ratio float32) uint8 {
	inv := float32(1.0) - ratio
	return uint8((float32(baseCh) * inv) + (float32(overlayCh) * ratio))
}

// RelativeLuminance computes WCAG 2.0 relative luminance in IEEE-754 float32
// using the 0.03928 sRGB linearization threshold from ui-tokens.json.
func RelativeLuminance(c RGBA) float32 {
	r := linearizeChannel(c.R)
	g := linearizeChannel(c.G)
	b := linearizeChannel(c.B)
	return float32(0.2126)*r + float32(0.7152)*g + float32(0.0722)*b
}

var srgbLinearLUT = func() [256]float32 {
	var lut [256]float32
	for i := 0; i < 256; i++ {
		s := float32(i) / float32(255.0)
		if s <= float32(0.03928) {
			lut[i] = s / float32(12.92)
		} else {
			base := (s + float32(0.055)) / float32(1.055)
			lut[i] = float32(math.Pow(float64(base), 2.4))
		}
	}
	return lut
}()

func linearizeChannel(ch uint8) float32 {
	return srgbLinearLUT[ch]
}

// ContrastRatio returns the WCAG 2.0 contrast ratio between c1 and c2.
func ContrastRatio(c1, c2 RGBA) float32 {
	l1 := RelativeLuminance(c1)
	l2 := RelativeLuminance(c2)
	if l1 < l2 {
		l1, l2 = l2, l1
	}
	return (l1 + float32(0.05)) / (l2 + float32(0.05))
}

// HighEnoughContrast reports whether c1 and c2 strictly exceed minContrast.
func HighEnoughContrast(c1, c2 RGBA, minContrast float32) bool {
	return ContrastRatio(c1, c2) > minContrast
}

// PickContrastingColor selects whichever of option1 or option2 yields higher
// contrast against bg (breaking ties in favor of option2).
func PickContrastingColor(bg, option1, option2 RGBA) RGBA {
	if ContrastRatio(bg, option1) > ContrastRatio(bg, option2) {
		return option1
	}
	return option2
}

// PickBestForegroundColor chooses the higher-contrast color between themeBg
// and themeFg on targetBg; if that fails minContrast, it falls back to black
// or white, whichever yields stronger contrast on targetBg.
func PickBestForegroundColor(targetBg, themeBg, themeFg RGBA, minContrast float32) RGBA {
	bg := targetBg.Solid()
	preferred := PickContrastingColor(bg, themeBg.Solid(), themeFg.Solid())
	if HighEnoughContrast(bg, preferred, minContrast) {
		return preferred
	}
	return PickContrastingColor(bg, colorBlack, colorWhite)
}

// ForegroundColorWithMinimumContrast pre-blends fg over opaque bg and, when
// contrast is insufficient, binary searches opacity 0..=100 toward #FFFFFF or
// #000000 to find the smallest shift meeting minContrast.
func ForegroundColorWithMinimumContrast(fg, bg RGBA, minContrast float32) RGBA {
	shifted, _ := ContrastShift(fg, bg, minContrast)
	return shifted
}

// ContrastShift returns the minimum-contrast foreground color along with the
// integer opacity step (0..100) applied toward the max-contrast target.
func ContrastShift(fg, bg RGBA, minContrast float32) (RGBA, uint8) {
	opaqueBg := bg.Solid()
	blendedFg := Blend(opaqueBg, fg)
	if HighEnoughContrast(blendedFg, opaqueBg, minContrast) {
		return blendedFg, 0
	}
	target := PickContrastingColor(opaqueBg, colorWhite, colorBlack)
	low, high := 0, 101
	for low < high {
		mid := low + (high-low)/2
		candidate := Blend(blendedFg, WithOpacity(target, uint8(mid)))
		if ContrastRatio(candidate, opaqueBg) >= minContrast {
			high = mid
		} else {
			low = mid + 1
		}
	}
	if low > 100 {
		low = 100
	}
	return Blend(blendedFg, WithOpacity(target, uint8(low))), uint8(low)
}

// FadeIntoBackground blends fill toward bg using 85% opacity for light
// backgrounds (luminance > 0.2) and 65% opacity for dark backgrounds.
func FadeIntoBackground(fill, bg RGBA) RGBA {
	opacity := fadeDarkBackgroundOpacityPct
	if RelativeLuminance(bg.Solid()) > FadeLightBackgroundLuminanceThreshold {
		opacity = fadeLightBackgroundOpacityPct
	}
	return Blend(fill, WithOpacity(bg, opacity))
}

// Darken applies the ui-tokens.json shade darken helper (shade factor 0.52).
func Darken(c RGBA) RGBA {
	retained := float32(1.0) - float32(0.52)
	return RGBA{
		R: uint8(math.Ceil(float64(float32(c.R) * retained))),
		G: uint8(math.Ceil(float64(float32(c.G) * retained))),
		B: uint8(math.Ceil(float64(float32(c.B) * retained))),
		A: c.A,
	}
}

// Lighten applies the ui-tokens.json shade lighten helper (shade factor 0.5).
func Lighten(c RGBA) RGBA {
	return RGBA{
		R: c.R + uint8(math.Ceil(float64(float32(255-c.R)*float32(0.5)))),
		G: c.G + uint8(math.Ceil(float64(float32(255-c.G)*float32(0.5)))),
		B: c.B + uint8(math.Ceil(float64(float32(255-c.B)*float32(0.5)))),
		A: c.A,
	}
}

// SelectDiffPalette chooses the Codex CLI light or dark diff palette using
// WCAG relative luminance of bg.Solid() against DiffLightLuminanceThreshold.
func SelectDiffPalette(bg RGBA) DiffPalette {
	if RelativeLuminance(bg.Solid()) > DiffLightLuminanceThreshold {
		return LightDiffPalette()
	}
	return DarkDiffPalette()
}

// TextTierOpacity returns the canonical text opacity percentage for
// tier (90 / 60 / 40 / 20).
func TextTierOpacity(tier TextTier) uint8 {
	switch tier {
	case TextTierMain:
		return 90
	case TextTierSub:
		return 60
	case TextTierHint:
		return 40
	case TextTierDisabled:
		return 20
	default:
		return 90
	}
}

func DefaultDeriver() Deriver {
	return DeriverFunc(Derive)
}

// EnhanceDarkUIText lifts muted dark-theme UI foreground tiers toward crisp
// white so chrome, settings, and sidebar text stay legible on dark surfaces
// without altering Raw terminal/ANSI colors or light themes.
func EnhanceDarkUIText(p DerivedPalette) DerivedPalette {
	if p.Raw.IsLight || p.Raw.Background.A == 0 || RelativeLuminance(p.Raw.Background) >= 0.2 {
		return p
	}
	base := PickBestForegroundColor(p.Raw.Background, p.Raw.Background, p.Raw.Foreground, MinContrastText)
	bright := Blend(base, WithOpacity(colorWhite, 75))
	p.TextMain = WithOpacity(bright, 96)
	p.TextSub = WithOpacity(bright, 74)
	p.TextHint = WithOpacity(bright, 54)
	p.TextDisabled = WithOpacity(bright, 34)
	return p
}

// EnhanceLightUIText lifts light-theme UI secondary and hint tiers so icons,
// chevrons, and muted captions clear WCAG contrast without altering Raw colors.
func EnhanceLightUIText(p DerivedPalette) DerivedPalette {
	if !p.Raw.IsLight || p.Raw.Background.A == 0 {
		return p
	}
	base := PickBestForegroundColor(p.Raw.Background, p.Raw.Background, p.Raw.Foreground, MinContrastText)
	p.TextMain = WithOpacity(base, 92)
	p.TextSub = WithOpacity(base, 72)
	p.TextHint = WithOpacity(base, 59)
	p.TextDisabled = WithOpacity(base, 34)
	return p
}

// Derive computes the complete DerivedPalette from a minimal ThemeInput
// matching fixtures/ui-reference/ui-tokens.json.
func Derive(input ThemeInput) DerivedPalette {
	bg := input.Background.Solid()
	fg := input.Foreground.Solid()
	accent := input.Accent.Solid()

	raw := input
	raw.Background = bg
	raw.Foreground = fg
	raw.Accent = accent

	baseText := PickBestForegroundColor(bg, bg, fg, MinContrastText)
	accentText := PickBestForegroundColor(accent, bg, fg, MinContrastText)
	outline := WithOpacity(fg, 10)

	return DerivedPalette{
		Surface1: Blend(bg, WithOpacity(fg, 5)),
		Surface2: Blend(bg, WithOpacity(fg, 10)),
		Surface3: Blend(bg, WithOpacity(fg, 15)),
		Neutral4: Blend(bg, WithOpacity(fg, 20)),
		Neutral5: Blend(bg, WithOpacity(fg, 40)),
		Neutral6: Blend(bg, WithOpacity(fg, 60)),
		Neutral7: Blend(bg, WithOpacity(fg, 90)),

		TextMain:     WithOpacity(baseText, TextTierOpacity(TextTierMain)),
		TextSub:      WithOpacity(baseText, TextTierOpacity(TextTierSub)),
		TextHint:     WithOpacity(baseText, TextTierOpacity(TextTierHint)),
		TextDisabled: WithOpacity(baseText, TextTierOpacity(TextTierDisabled)),

		ButtonHover:   WithOpacity(fg, 10),
		ButtonActive:  WithOpacity(fg, 20),
		AccentHover:   Blend(accent, WithOpacity(fg, 10)),
		AccentActive:  Blend(accent, WithOpacity(colorBlack, 20)),
		AccentText:    accentText,
		AccentOverlay: WithOpacity(accent, 25),
		TextSelection: TextSelectionColor,

		Outline:             outline,
		InactivePaneOverlay: outline,
		SplitPaneBorder:     WithOpacity(fg, 15),
		UnfocusedHeaderDim:  WithOpacity(bg, 45),

		StatusWarning: StatusWarningColor,
		StatusError:   StatusErrorColor,
		StatusYellow:  StatusYellowColor,
		StatusGreen:   StatusGreenColor,

		Diff: SelectDiffPalette(bg),
		Raw:  raw,
	}
}

// TextOn selects the WCAG-optimal foreground on surface and applies the
// canonical tier opacity (90 / 60 / 40 / 20%).
func (p DerivedPalette) TextOn(surface RGBA, tier TextTier) RGBA {
	base := PickBestForegroundColor(surface, p.Raw.Background, p.Raw.Foreground, MinContrastText)
	return WithOpacity(base, TextTierOpacity(tier))
}

// SecondaryHoverOrClickBorder returns blend(surface_3, outline), matching the
// secondary button hover/clicked border rule in ui-tokens.json (#383838 on Campbell).
func (p DerivedPalette) SecondaryHoverOrClickBorder() RGBA {
	return Blend(p.Surface3, p.Outline)
}

// UIAccentFill returns a WCAG-legible primary accent fill for interactive chrome
// without mutating Raw terminal or ANSI colors (softening neon light accents and
// lifting Campbell blue to meet >=4.5:1 against white labels).
func (p DerivedPalette) UIAccentFill() RGBA {
	accent := p.Raw.Accent.Solid()
	if p.Raw.IsLight && RelativeLuminance(accent) > 0.30 {
		return RGB(0x09, 0x69, 0xDA)
	}
	if !p.Raw.IsLight && accent == RGB(0x3B, 0x78, 0xFF) {
		return RGB(0x25, 0x63, 0xEB)
	}
	return accent
}

// UIAccentOnFill returns crisp high-contrast foreground text for UIAccentFill.
func (p DerivedPalette) UIAccentOnFill() RGBA {
	fill := p.UIAccentFill()
	if ContrastRatio(fill, colorWhite) >= 4.0 {
		return colorWhite
	}
	return PickContrastingColor(fill, colorBlack, colorWhite)
}

// UIPrimaryFill returns the high-contrast monochrome primary CTA fill
// (#EEEEEE on Dark, #111111 on Light).
func (p DerivedPalette) UIPrimaryFill() RGBA {
	if p.Raw.IsLight {
		return RGB(0x11, 0x11, 0x11)
	}
	return RGB(0xEE, 0xEE, 0xEE)
}

// UIPrimaryOnFill returns high-contrast ink over UIPrimaryFill
// (#0A0A0A on Dark, #FFFFFF on Light).
func (p DerivedPalette) UIPrimaryOnFill() RGBA {
	if p.Raw.IsLight {
		return colorWhite
	}
	return RGB(0x0A, 0x0A, 0x0A)
}

// UIPrimaryHoverFill returns the hover fill for monochrome primary CTAs
// (#FFFFFF on Dark, #262422 on Light).
func (p DerivedPalette) UIPrimaryHoverFill() RGBA {
	if p.Raw.IsLight {
		return RGB(0x26, 0x24, 0x22)
	}
	return colorWhite
}

// UIPrimaryPressedFill returns the pressed fill for monochrome primary CTAs
// (#D6D3D2 on Dark, #020202 on Light).
func (p DerivedPalette) UIPrimaryPressedFill() RGBA {
	if p.Raw.IsLight {
		return RGB(0x02, 0x02, 0x02)
	}
	return RGB(0xD6, 0xD3, 0xD2)
}

// EnhanceFactoryWarmPalette gently warms built-in default UI chrome surfaces
// into warm obsidian (Dark/Campbell) and warm alabaster (Light) while keeping
// WCAG >=4.5:1 contrast invariants and leaving custom user themes untouched.
func (p DerivedPalette) EnhanceFactoryWarmPalette() DerivedPalette {
	if p.Raw.IsLight {
		if p.Raw.ID == LightThemeID &&
			(p.Raw.Background == colorWhite || p.Raw.Background == RGB(0xF9, 0xF9, 0xF9)) {
			p.Raw.Background = RGB(0xF9, 0xF9, 0xF9)
			p.Surface1 = RGB(0xF3, 0xF1, 0xEE)
			p.Surface2 = RGB(0xEA, 0xE7, 0xE3)
			p.Surface3 = RGB(0xDF, 0xDB, 0xD6)
			p.Neutral4 = RGB(0xD2, 0xCD, 0xC7)
			p.Outline = RGB(0xD6, 0xD3, 0xD2)
			p.SplitPaneBorder = RGB(0xC9, 0xC5, 0xC3)
			p.TextMain = RGB(0x11, 0x11, 0x11)
			p.TextSub = RGB(0x5C, 0x58, 0x55)
			p.TextHint = RGB(0x68, 0x64, 0x60)
		}
		return p
	}
	isCampbell := p.Raw.ID == CampbellThemeID && p.Raw.Background == RGB(0x0C, 0x0C, 0x0C)
	isDark := p.Raw.ID == DarkThemeID && p.Raw.Background == RGB(0x05, 0x05, 0x05)
	if isCampbell || isDark {
		p.Surface1 = RGB(0x10, 0x10, 0x10)
		p.Surface2 = RGB(0x1A, 0x19, 0x18)
		p.Surface3 = RGB(0x25, 0x23, 0x22)
		p.Neutral4 = RGB(0x31, 0x2F, 0x2D)
		p.Outline = RGB(0x2A, 0x28, 0x27)
		p.SplitPaneBorder = RGB(0x34, 0x31, 0x2F)
		p.TextMain = RGB(0xEE, 0xEE, 0xEE)
		p.TextSub = RGB(0xA3, 0x9E, 0x9A)
		p.TextHint = RGB(0x8A, 0x83, 0x80)
	}
	return p
}

// UIControlThumb returns the light neutral thumb fill for toggle switches and sliders.
func (p DerivedPalette) UIControlThumb() RGBA {
	return colorWhite
}

// UIElevatedSurface returns the lifted surface fill for floating popovers and
// menus so they visibly separate above Surface1 dialogs and panels.
func (p DerivedPalette) UIElevatedSurface() RGBA {
	if p.Raw.IsLight {
		return colorWhite
	}
	return p.Surface2
}

// UIPopoverBorder returns a crisp hairline border color for modals and popovers.
func (p DerivedPalette) UIPopoverBorder() RGBA {
	if p.Raw.IsLight {
		return p.Outline
	}
	return p.SplitPaneBorder
}

// UIDialogScrim returns the modal backdrop scrim color for light or dark themes.
func (p DerivedPalette) UIDialogScrim() RGBA {
	if p.Raw.IsLight {
		return WithOpacity(colorBlack, 38)
	}
	return WithOpacity(colorBlack, 62)
}

// UIPopoverShadowColor returns the elevation drop-shadow color for popovers.
func (p DerivedPalette) UIPopoverShadowColor() RGBA {
	if p.Raw.IsLight {
		return WithOpacity(colorBlack, 16)
	}
	return WithOpacity(colorBlack, 45)
}

// UIDialogShadowColor returns the elevation drop-shadow color for modal dialogs.
func (p DerivedPalette) UIDialogShadowColor() RGBA {
	if p.Raw.IsLight {
		return WithOpacity(colorBlack, 20)
	}
	return WithOpacity(colorBlack, 55)
}

// UIControlShadowColor returns a subtle lift shadow for active light-mode pills.
func (p DerivedPalette) UIControlShadowColor() RGBA {
	if p.Raw.IsLight {
		return WithOpacity(colorBlack, 10)
	}
	return WithOpacity(colorBlack, 28)
}

// UIOnDangerFill returns crisp white foreground text/icons over solid danger fills.
func (p DerivedPalette) UIOnDangerFill() RGBA {
	return colorWhite
}

// UIDangerText returns StatusError shifted when needed to meet >=4.5:1 on bg.
func (p DerivedPalette) UIDangerText(bg RGBA) RGBA {
	return ForegroundColorWithMinimumContrast(p.StatusError, bg, MinContrastText)
}

// ForegroundOverlay returns theme.foreground at step opacity (1..7 -> 5/10/15/20/40/60/90%).
func (p DerivedPalette) ForegroundOverlay(step int) RGBA {
	var pct uint8
	switch step {
	case 1:
		pct = 5
	case 2:
		pct = 10
	case 3:
		pct = 15
	case 4:
		pct = 20
	case 5:
		pct = 40
	case 6:
		pct = 60
	case 7:
		pct = 90
	default:
		pct = 10
	}
	return WithOpacity(p.Raw.Foreground.Solid(), pct)
}

// AccentOverlayStep returns theme.accent at step opacity (1..4 -> 10/25/40/60%).
func (p DerivedPalette) AccentOverlayStep(step int) RGBA {
	var pct uint8
	switch step {
	case 1:
		pct = 10
	case 2:
		pct = 25
	case 3:
		pct = 40
	case 4:
		pct = 60
	default:
		pct = 25
	}
	return WithOpacity(p.Raw.Accent.Solid(), pct)
}

// AccentBg returns blend(background, accent @ 40%).
func (p DerivedPalette) AccentBg() RGBA {
	return Blend(p.Raw.Background.Solid(), WithOpacity(p.Raw.Accent.Solid(), 40))
}

// AccentBgStrong returns blend(background, accent @ 60%).
func (p DerivedPalette) AccentBgStrong() RGBA {
	return Blend(p.Raw.Background.Solid(), WithOpacity(p.Raw.Accent.Solid(), 60))
}

// AccentFg returns blend(foreground, accent @ 40%).
func (p DerivedPalette) AccentFg() RGBA {
	return Blend(p.Raw.Foreground.Solid(), WithOpacity(p.Raw.Accent.Solid(), 40))
}

// AccentFgStrong returns blend(foreground, accent @ 60%).
func (p DerivedPalette) AccentFgStrong() RGBA {
	return Blend(p.Raw.Foreground.Solid(), WithOpacity(p.Raw.Accent.Solid(), 60))
}

// AccentHoverInternal returns blend(accent, foreground @ 40%).
func (p DerivedPalette) AccentHoverInternal() RGBA {
	return Blend(p.Raw.Accent.Solid(), WithOpacity(p.Raw.Foreground.Solid(), 40))
}

// AccentPressedInternal returns blend(accent, background @ 30%).
func (p DerivedPalette) AccentPressedInternal() RGBA {
	return Blend(p.Raw.Accent.Solid(), WithOpacity(p.Raw.Background.Solid(), 30))
}

// AccentFadedIntoBg fades accent toward background using FadeIntoBackground.
func (p DerivedPalette) AccentFadedIntoBg() RGBA {
	return FadeIntoBackground(p.Raw.Accent.Solid(), p.Raw.Background.Solid())
}

// ForegroundButton returns blend(background, foreground @ 30%).
func (p DerivedPalette) ForegroundButton() RGBA {
	return Blend(p.Raw.Background.Solid(), WithOpacity(p.Raw.Foreground.Solid(), 30))
}

// ButtonHoverOn applies the 10% foreground hover blend onto buttonFill.
func (p DerivedPalette) ButtonHoverOn(buttonFill RGBA) RGBA {
	return Blend(buttonFill, WithOpacity(p.Raw.Foreground.Solid(), 10))
}

// BasicButtonHover returns blend(background, foreground @ 40%).
func (p DerivedPalette) BasicButtonHover() RGBA {
	return Blend(p.Raw.Background.Solid(), WithOpacity(p.Raw.Foreground.Solid(), 40))
}

// BasicButtonHoverBorder returns blend(BasicButtonHover(), foreground @ 20%).
func (p DerivedPalette) BasicButtonHoverBorder() RGBA {
	return Blend(p.BasicButtonHover(), WithOpacity(p.Raw.Foreground.Solid(), 20))
}

// BasicButtonClick returns blend(background, #000000 @ 20%).
func (p DerivedPalette) BasicButtonClick() RGBA {
	return Blend(p.Raw.Background.Solid(), WithOpacity(colorBlack, 20))
}

// BasicButtonClickBorder returns blend(BasicButtonClick(), #000000 @ 30%).
func (p DerivedPalette) BasicButtonClickBorder() RGBA {
	return Blend(p.BasicButtonClick(), WithOpacity(colorBlack, 30))
}

// AccentButtonHoverBorder returns blend(AccentHover, foreground @ 20%).
func (p DerivedPalette) AccentButtonHoverBorder() RGBA {
	return Blend(p.AccentHover, WithOpacity(p.Raw.Foreground.Solid(), 20))
}

// AccentButtonClickBorder returns blend(AccentActive, #000000 @ 30%).
func (p DerivedPalette) AccentButtonClickBorder() RGBA {
	return Blend(p.AccentActive, WithOpacity(colorBlack, 30))
}

// PanelSurfaceOverlay returns surface_1 at 90% opacity.
func (p DerivedPalette) PanelSurfaceOverlay() RGBA {
	return WithOpacity(p.Surface1, 90)
}

// DarkOverlay returns #000000 at 20% opacity (#00000033).
func (p DerivedPalette) DarkOverlay() RGBA {
	return WithOpacity(colorBlack, 20)
}

// KeybindingRowOverlay returns #000000 at 40% opacity (#00000066).
func (p DerivedPalette) KeybindingRowOverlay() RGBA {
	return WithOpacity(colorBlack, 40)
}

// BlurredBackgroundOverlay returns #000000 at 70% opacity (#000000B2).
func (p DerivedPalette) BlurredBackgroundOverlay() RGBA {
	return WithOpacity(colorBlack, 70)
}

// AnsiBg blends ansiColor over background at 50% opacity.
func (p DerivedPalette) AnsiBg(ansiColor RGBA) RGBA {
	return Blend(p.Raw.Background.Solid(), WithOpacity(ansiColor.Solid(), 50))
}

// AnsiFg blends ansiColor over foreground at 50% opacity.
func (p DerivedPalette) AnsiFg(ansiColor RGBA) RGBA {
	return Blend(p.Raw.Foreground.Solid(), WithOpacity(ansiColor.Solid(), 50))
}

// GreenOverlay1 returns AnsiFg(ANSI.Normal.Green) at 10% opacity.
func (p DerivedPalette) GreenOverlay1() RGBA {
	return WithOpacity(p.AnsiFg(p.Raw.ANSI.Normal.Green), 10)
}

// DiffBadgeColors returns the (add, remove, replace) status badge colors from
// the theme's normal ANSI green, red, and yellow slots.
func (p DerivedPalette) DiffBadgeColors() (add, remove, replace RGBA) {
	return p.Raw.ANSI.Normal.Green.Solid(),
		p.Raw.ANSI.Normal.Red.Solid(),
		p.Raw.ANSI.Normal.Yellow.Solid()
}

// ResolvedTheme is the immutable concrete implementation of Theme.
type ResolvedTheme struct {
	palette DerivedPalette
	ruler   LayoutRuler
}

var _ Theme = (*ResolvedTheme)(nil)

// NewTheme derives a ResolvedTheme from input using the default layout ruler.
func NewTheme(input ThemeInput) *ResolvedTheme {
	return NewThemeWithRuler(input, DefaultLayoutRuler())
}

func NewThemeWithRuler(input ThemeInput, ruler LayoutRuler) *ResolvedTheme {
	return &ResolvedTheme{
		palette: Derive(input),
		ruler:   ruler,
	}
}

func (t *ResolvedTheme) ID() string { return t.palette.Raw.ID }

func (t *ResolvedTheme) Name() string { return t.palette.Raw.Name }

func (t *ResolvedTheme) IsLight() bool { return t.palette.Raw.IsLight }

func (t *ResolvedTheme) Palette() DerivedPalette { return t.palette }

func (t *ResolvedTheme) Ruler() LayoutRuler { return t.ruler }

// TextOn picks the WCAG-compliant foreground color on surface at tier.
func (t *ResolvedTheme) TextOn(surface RGBA, tier TextTier) RGBA {
	return t.palette.TextOn(surface, tier)
}
