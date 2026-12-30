package theme

import "math"

const (
	// MinContrastText is the WCAG 2.0 AA minimum contrast ratio for normal text.
	MinContrastText float32 = 4.5
	// MinContrastNonText is the WCAG 2.0 minimum contrast ratio for UI graphics.
	MinContrastNonText float32 = 3.0

	DiffLightLuminanceThreshold float32 = 0.5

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

var (
	StatusWarningColor = RGB(statusWarningR, statusWarningG, statusWarningB)
	StatusErrorColor   = RGB(statusErrorR, statusErrorG, statusErrorB)
	StatusYellowColor  = RGB(statusYellowR, statusYellowG, statusYellowB)
	StatusGreenColor   = RGB(statusGreenR, statusGreenG, statusGreenB)
	FillSuccessColor   = RGB(0x00, 0x8E, 0x41)
	TextSelectionColor = RGBA{R: textSelectionR, G: textSelectionG, B: textSelectionB, A: textSelectionA}
)

// WithOpacity scales c.A by opacityPct (clamped 0..100) using IEEE-754 float32 truncation.
func WithOpacity(c RGBA, opacityPct uint8) RGBA {
	if opacityPct > 100 {
		opacityPct = 100
	}
	factor := float32(opacityPct) / float32(100.0)
	c.A = uint8(float32(c.A) * factor)
	return c
}

// Blend composites overlay over base using IEEE-754 float32 alpha blending with ceil ratio.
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

// RelativeLuminance computes WCAG 2.0 relative luminance in float32 (0.03928 sRGB threshold).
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

func ContrastRatio(c1, c2 RGBA) float32 {
	l1 := RelativeLuminance(c1)
	l2 := RelativeLuminance(c2)
	if l1 < l2 {
		l1, l2 = l2, l1
	}
	return (l1 + float32(0.05)) / (l2 + float32(0.05))
}

// HighEnoughContrast reports whether ContrastRatio(c1, c2) strictly exceeds minContrast.
func HighEnoughContrast(c1, c2 RGBA, minContrast float32) bool {
	return ContrastRatio(c1, c2) > minContrast
}

// PickContrastingColor returns whichever of option1 or option2 has higher contrast on bg (ties favor option2).
func PickContrastingColor(bg, option1, option2 RGBA) RGBA {
	if ContrastRatio(bg, option1) > ContrastRatio(bg, option2) {
		return option1
	}
	return option2
}

// PickBestForegroundColor picks the higher-contrast of themeBg/themeFg on targetBg,
// falling back to black or white if neither exceeds minContrast.
func PickBestForegroundColor(targetBg, themeBg, themeFg RGBA, minContrast float32) RGBA {
	bg := targetBg.Solid()
	preferred := PickContrastingColor(bg, themeBg.Solid(), themeFg.Solid())
	if HighEnoughContrast(bg, preferred, minContrast) {
		return preferred
	}
	return PickContrastingColor(bg, colorBlack, colorWhite)
}

// ForegroundColorWithMinimumContrast shifts blended fg toward white or black until it meets minContrast on bg.
func ForegroundColorWithMinimumContrast(fg, bg RGBA, minContrast float32) RGBA {
	shifted, _ := ContrastShift(fg, bg, minContrast)
	return shifted
}

// ContrastShift returns the minimum-contrast foreground color and opacity shift (0..100) applied.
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

func FadeIntoBackground(fill, bg RGBA) RGBA {
	opacity := fadeDarkBackgroundOpacityPct
	if RelativeLuminance(bg.Solid()) > FadeLightBackgroundLuminanceThreshold {
		opacity = fadeLightBackgroundOpacityPct
	}
	return Blend(fill, WithOpacity(bg, opacity))
}

func Darken(c RGBA) RGBA {
	retained := float32(1.0) - float32(0.52)
	return RGBA{
		R: uint8(math.Ceil(float64(float32(c.R) * retained))),
		G: uint8(math.Ceil(float64(float32(c.G) * retained))),
		B: uint8(math.Ceil(float64(float32(c.B) * retained))),
		A: c.A,
	}
}

func Lighten(c RGBA) RGBA {
	return RGBA{
		R: c.R + uint8(math.Ceil(float64(float32(255-c.R)*float32(0.5)))),
		G: c.G + uint8(math.Ceil(float64(float32(255-c.G)*float32(0.5)))),
		B: c.B + uint8(math.Ceil(float64(float32(255-c.B)*float32(0.5)))),
		A: c.A,
	}
}

func SelectDiffPalette(bg RGBA) DiffPalette {
	if RelativeLuminance(bg.Solid()) > DiffLightLuminanceThreshold {
		return LightDiffPalette()
	}
	return DarkDiffPalette()
}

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

// EnhanceDarkUIText lifts dark-theme UI text tiers without modifying Raw terminal/ANSI colors.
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

// EnhanceLightUIText lifts light-theme secondary/hint text tiers without modifying Raw colors.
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

func (p DerivedPalette) TextOn(surface RGBA, tier TextTier) RGBA {
	base := PickBestForegroundColor(surface, p.Raw.Background, p.Raw.Foreground, MinContrastText)
	return WithOpacity(base, TextTierOpacity(tier))
}

func (p DerivedPalette) SecondaryHoverOrClickBorder() RGBA {
	return Blend(p.Surface3, p.Outline)
}

// UIAccentFill returns a WCAG-legible chrome accent without mutating Raw terminal colors
// (softening bright light-theme accents and lifting Campbell blue for >=4.5:1 contrast).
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

func (p DerivedPalette) UIAccentOnFill() RGBA {
	fill := p.UIAccentFill()
	if ContrastRatio(fill, colorWhite) >= 4.0 {
		return colorWhite
	}
	return PickContrastingColor(fill, colorBlack, colorWhite)
}

func (p DerivedPalette) UIPrimaryFill() RGBA {
	if p.Raw.IsLight {
		return RGB(0x11, 0x11, 0x11)
	}
	return RGB(0xEE, 0xEE, 0xEE)
}

func (p DerivedPalette) UIPrimaryOnFill() RGBA {
	if p.Raw.IsLight {
		return colorWhite
	}
	return RGB(0x0A, 0x0A, 0x0A)
}

func (p DerivedPalette) UIPrimaryHoverFill() RGBA {
	if p.Raw.IsLight {
		return RGB(0x26, 0x24, 0x22)
	}
	return colorWhite
}

func (p DerivedPalette) UIPrimaryPressedFill() RGBA {
	if p.Raw.IsLight {
		return RGB(0x02, 0x02, 0x02)
	}
	return RGB(0xD6, 0xD3, 0xD2)
}

// EnhanceFactoryWarmPalette warms built-in default UI surfaces while leaving custom themes untouched.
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

func (p DerivedPalette) UIControlThumb() RGBA {
	return colorWhite
}

func (p DerivedPalette) UIElevatedSurface() RGBA {
	if p.Raw.IsLight {
		return colorWhite
	}
	return p.Surface2
}

// UIChatCanvas returns the shared canvas surface used by Chat and the right sidebar.
func (p DerivedPalette) UIChatCanvas() RGBA {
	if p.Raw.IsLight {
		return colorWhite
	}
	bg := p.Raw.Background.Solid()
	isNeutralDark := bg.R == bg.G && bg.G == bg.B && bg.R <= 0x1C
	isDefaultDark := p.Raw.ID == "" || p.Raw.ID == CampbellThemeID || p.Raw.ID == DarkThemeID || isNeutralDark
	if isDefaultDark {
		return RGB(0x1C, 0x1C, 0x1C)
	}
	fg := p.Raw.Foreground.Solid()
	if fg.R == 0 && fg.G == 0 && fg.B == 0 {
		fg = RGB(0xF0, 0xF0, 0xF0)
	}
	return Blend(bg, WithOpacity(fg, 5))
}

// UIChatSurface returns a subtle raised card/input surface over UIChatCanvas.
func (p DerivedPalette) UIChatSurface() RGBA {
	canvas := p.UIChatCanvas().Solid()
	if p.Raw.IsLight {
		return Blend(canvas, WithOpacity(colorBlack, 4))
	}
	fg := p.Raw.Foreground.Solid()
	if fg.R == 0 && fg.G == 0 && fg.B == 0 {
		fg = RGB(0xF0, 0xF0, 0xF0)
	}
	return Blend(canvas, WithOpacity(fg, 4))
}

// UIChatSurfaceHover returns the hover/selection surface fill over UIChatCanvas.
func (p DerivedPalette) UIChatSurfaceHover() RGBA {
	canvas := p.UIChatCanvas().Solid()
	if p.Raw.IsLight {
		return Blend(canvas, WithOpacity(colorBlack, 6))
	}
	fg := p.Raw.Foreground.Solid()
	if fg.R == 0 && fg.G == 0 && fg.B == 0 {
		fg = RGB(0xF0, 0xF0, 0xF0)
	}
	return Blend(canvas, WithOpacity(fg, 7))
}

func (p DerivedPalette) UIPopoverBorder() RGBA {
	if p.Raw.IsLight {
		return p.Outline
	}
	return p.SplitPaneBorder
}

func (p DerivedPalette) UIDialogScrim() RGBA {
	if p.Raw.IsLight {
		return WithOpacity(colorBlack, 38)
	}
	return WithOpacity(colorBlack, 62)
}

func (p DerivedPalette) UIPopoverShadowColor() RGBA {
	if p.Raw.IsLight {
		return WithOpacity(colorBlack, 16)
	}
	return WithOpacity(colorBlack, 45)
}

func (p DerivedPalette) UIDialogShadowColor() RGBA {
	if p.Raw.IsLight {
		return WithOpacity(colorBlack, 20)
	}
	return WithOpacity(colorBlack, 55)
}

func (p DerivedPalette) UIControlShadowColor() RGBA {
	if p.Raw.IsLight {
		return WithOpacity(colorBlack, 10)
	}
	return WithOpacity(colorBlack, 28)
}

func (p DerivedPalette) UIOnDangerFill() RGBA {
	return colorWhite
}

func (p DerivedPalette) UIDangerText(bg RGBA) RGBA {
	return ForegroundColorWithMinimumContrast(p.StatusError, bg, MinContrastText)
}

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

func (p DerivedPalette) AccentBg() RGBA {
	return Blend(p.Raw.Background.Solid(), WithOpacity(p.Raw.Accent.Solid(), 40))
}

func (p DerivedPalette) AccentBgStrong() RGBA {
	return Blend(p.Raw.Background.Solid(), WithOpacity(p.Raw.Accent.Solid(), 60))
}

func (p DerivedPalette) AccentFg() RGBA {
	return Blend(p.Raw.Foreground.Solid(), WithOpacity(p.Raw.Accent.Solid(), 40))
}

func (p DerivedPalette) AccentFgStrong() RGBA {
	return Blend(p.Raw.Foreground.Solid(), WithOpacity(p.Raw.Accent.Solid(), 60))
}

func (p DerivedPalette) AccentHoverInternal() RGBA {
	return Blend(p.Raw.Accent.Solid(), WithOpacity(p.Raw.Foreground.Solid(), 40))
}

func (p DerivedPalette) AccentPressedInternal() RGBA {
	return Blend(p.Raw.Accent.Solid(), WithOpacity(p.Raw.Background.Solid(), 30))
}

func (p DerivedPalette) AccentFadedIntoBg() RGBA {
	return FadeIntoBackground(p.Raw.Accent.Solid(), p.Raw.Background.Solid())
}

func (p DerivedPalette) ForegroundButton() RGBA {
	return Blend(p.Raw.Background.Solid(), WithOpacity(p.Raw.Foreground.Solid(), 30))
}

func (p DerivedPalette) ButtonHoverOn(buttonFill RGBA) RGBA {
	return Blend(buttonFill, WithOpacity(p.Raw.Foreground.Solid(), 10))
}

func (p DerivedPalette) BasicButtonHover() RGBA {
	return Blend(p.Raw.Background.Solid(), WithOpacity(p.Raw.Foreground.Solid(), 40))
}

func (p DerivedPalette) BasicButtonHoverBorder() RGBA {
	return Blend(p.BasicButtonHover(), WithOpacity(p.Raw.Foreground.Solid(), 20))
}

func (p DerivedPalette) BasicButtonClick() RGBA {
	return Blend(p.Raw.Background.Solid(), WithOpacity(colorBlack, 20))
}

func (p DerivedPalette) BasicButtonClickBorder() RGBA {
	return Blend(p.BasicButtonClick(), WithOpacity(colorBlack, 30))
}

func (p DerivedPalette) AccentButtonHoverBorder() RGBA {
	return Blend(p.AccentHover, WithOpacity(p.Raw.Foreground.Solid(), 20))
}

func (p DerivedPalette) AccentButtonClickBorder() RGBA {
	return Blend(p.AccentActive, WithOpacity(colorBlack, 30))
}

func (p DerivedPalette) PanelSurfaceOverlay() RGBA {
	return WithOpacity(p.Surface1, 90)
}

func (p DerivedPalette) DarkOverlay() RGBA {
	return WithOpacity(colorBlack, 20)
}

func (p DerivedPalette) KeybindingRowOverlay() RGBA {
	return WithOpacity(colorBlack, 40)
}

func (p DerivedPalette) BlurredBackgroundOverlay() RGBA {
	return WithOpacity(colorBlack, 70)
}

func (p DerivedPalette) AnsiBg(ansiColor RGBA) RGBA {
	return Blend(p.Raw.Background.Solid(), WithOpacity(ansiColor.Solid(), 50))
}

func (p DerivedPalette) AnsiFg(ansiColor RGBA) RGBA {
	return Blend(p.Raw.Foreground.Solid(), WithOpacity(ansiColor.Solid(), 50))
}

func (p DerivedPalette) GreenOverlay1() RGBA {
	return WithOpacity(p.AnsiFg(p.Raw.ANSI.Normal.Green), 10)
}

func (p DerivedPalette) DiffBadgeColors() (add, remove, replace RGBA) {
	return p.Raw.ANSI.Normal.Green.Solid(),
		p.Raw.ANSI.Normal.Red.Solid(),
		p.Raw.ANSI.Normal.Yellow.Solid()
}

type ResolvedTheme struct {
	palette DerivedPalette
	ruler   LayoutRuler
}

var _ Theme = (*ResolvedTheme)(nil)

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

func (t *ResolvedTheme) TextOn(surface RGBA, tier TextTier) RGBA {
	return t.palette.TextOn(surface, tier)
}
