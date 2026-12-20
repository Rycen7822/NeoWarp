package chat

import (
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	s "github.com/egoist/mygo/style"
)

// Chat corner radius scale: tight architectural radii for composer surfaces
// and soft radii for all other chat transcript, card, and overlay elements.
const (
	ComposerRadius      float32 = kit.RadiusLG
	ComposerInnerRadius float32 = kit.RadiusMD
	ChatRadiusSM        float32 = 6
	ChatRadiusMD        float32 = 8
	ChatRadiusLG        float32 = 10
	ChatRadiusXL        float32 = 14
	ChatRadiusPill      float32 = 999
)

type chatTokens struct {
	Tokens         kit.Tokens
	IsLight        bool
	FontScale      int
	ScaleFactor    float32
	UIFontFamily   string
	MonoFontFamily string
	BorderWidth    float32

	BodySize    float32
	UISize      float32
	CaptionSize float32
	MicroSize   float32
	CodeSize    float32

	CanvasRGBA theme.RGBA

	CanvasBG     s.Color
	SheetBG      s.Color
	ComposerBG   s.Color
	TrayBG       s.Color
	CodeBG       s.Color
	InlineCodeBG s.Color
	UserBubbleBG s.Color
	PopoverBG    s.Color
	NoticeBG     s.Color
	SecurityBG   s.Color

	BodyInk   s.Color
	StrongInk s.Color
	MutedInk  s.Color
	HintInk   s.Color
	FgBase    s.Color

	HairlineSubtle   s.Color
	HairlineDefault  s.Color
	HairlineComposer s.Color
	HairlineStrong   s.Color
	InlineCodeBorder s.Color

	FocusRing s.Color

	ErrorInk    s.Color
	WarnInk     s.Color
	WarnIcon    s.Color
	SuccessInk  s.Color
	LinkInk     s.Color
	ErrorTint   s.Color
	WarnTint    s.Color
	SuccessTint s.Color

	DiffAddBG       s.Color
	DiffAddInlineBG s.Color
	DiffDelBG       s.Color
	DiffDelInlineBG s.Color
	DiffAddInk      s.Color
	DiffDelInk      s.Color
	DiffAddRGBA     theme.RGBA
	DiffAddInRGBA   theme.RGBA
	DiffDelRGBA     theme.RGBA
	DiffDelInRGBA   theme.RGBA

	HoverBG            s.Color
	ActiveBG           s.Color
	SubtleFill         s.Color
	DisabledFill       s.Color
	PrimaryFill        s.Color
	PrimaryOnFill      s.Color
	PrimaryHoverFill   s.Color
	SecondaryFill      s.Color
	SecondaryHoverFill s.Color
	SelectionBG        s.Color
	FindMatchBG        s.Color
	FindActiveMatchBG  s.Color
	QuestionHeaderBG   s.Color
	QuestionBorder     s.Color
	SheetScrimBG       s.Color
	LightboxScrimBG    s.Color
	UnreadInk          s.Color
}

func resolveChatTokens(tokens kit.Tokens, fontScale int) chatTokens {
	t := kit.ResolveTokensOrDefault(tokens)
	p := t.Palette
	clamped := ClampFontScale(fontScale)
	factor := float32(clamped) / 100.0
	borderW := float32(t.Ruler.PanelSeparatorWidth)
	if borderW <= 0 {
		borderW = 1
	}

	ct := chatTokens{
		Tokens:         t,
		IsLight:        p.Raw.IsLight,
		FontScale:      clamped,
		ScaleFactor:    factor,
		UIFontFamily:   t.UIFont.Family,
		MonoFontFamily: t.TerminalFont.Family,
		BorderWidth:    borderW,
		BodySize:       max(13.5*factor, 11),
		UISize:         max(12.5*factor, 10.5),
		CaptionSize:    max(11.5*factor, 10),
		MicroSize:      max(10.5*factor, 9.5),
		CodeSize:       max(12.0*factor, 10),
		FindMatchBG:    kit.Color(theme.RGBA{R: 0xFA, G: 0xCC, B: 0x15, A: 255}).Alpha(0.45),
		FindActiveMatchBG: kit.Color(theme.RGBA{
			R: 0xFB, G: 0x92, B: 0x3C, A: 255,
		}).Alpha(0.60),
		SheetScrimBG:    kit.Color(theme.RGBA{R: 0x00, G: 0x00, B: 0x00, A: 255}).Alpha(0.35),
		LightboxScrimBG: kit.Color(theme.RGBA{R: 0x00, G: 0x00, B: 0x00, A: 255}).Alpha(0.80),
	}

	if p.Raw.IsLight {
		fgBase := kit.Color(theme.RGBA{R: 0x0A, G: 0x0A, B: 0x0A, A: 255})
		ct.CanvasRGBA = theme.RGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 255}
		ct.CanvasBG = kit.Color(ct.CanvasRGBA)
		ct.SheetBG = kit.Color(theme.RGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 255})
		ct.ComposerBG = kit.Color(theme.RGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 255})
		ct.TrayBG = kit.Color(theme.RGBA{R: 0xF5, G: 0xF5, B: 0xF5, A: 255})
		ct.CodeBG = kit.Color(theme.RGBA{R: 0xFA, G: 0xFA, B: 0xFA, A: 255})
		ct.InlineCodeBG = kit.Color(theme.RGBA{R: 0xF5, G: 0xF5, B: 0xF5, A: 255})
		ct.UserBubbleBG = kit.Color(theme.RGBA{R: 0xF5, G: 0xF5, B: 0xF5, A: 255})
		ct.PopoverBG = kit.Color(theme.RGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 255})
		ct.NoticeBG = kit.Color(theme.RGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 255})
		ct.SecurityBG = kit.Color(theme.RGBA{R: 0xFA, G: 0xFA, B: 0xFA, A: 255})

		ct.BodyInk = kit.Color(theme.RGBA{R: 0x27, G: 0x27, B: 0x27, A: 255})
		ct.StrongInk = kit.Color(theme.RGBA{R: 0x0F, G: 0x0F, B: 0x0F, A: 255})
		ct.MutedInk = kit.Color(theme.RGBA{R: 0x69, G: 0x69, B: 0x69, A: 255})
		ct.HintInk = kit.Color(theme.RGBA{R: 0x76, G: 0x76, B: 0x76, A: 255})
		ct.FgBase = fgBase

		ct.HairlineSubtle = fgBase.Alpha(0.07)
		ct.HairlineDefault = fgBase.Alpha(0.10)
		ct.HairlineComposer = fgBase.Alpha(0.11)
		ct.HairlineStrong = fgBase.Alpha(0.16)
		ct.InlineCodeBorder = fgBase.Alpha(0.09)
		ct.FocusRing = fgBase.Alpha(0.45)

		ct.ErrorInk = kit.Color(theme.RGBA{R: 0xE4, G: 0x00, B: 0x14, A: 255})
		ct.WarnInk = kit.Color(theme.RGBA{R: 0x90, G: 0x63, B: 0x06, A: 255})
		ct.WarnIcon = kit.Color(theme.RGBA{R: 0xCA, G: 0x8A, B: 0x04, A: 255})
		ct.SuccessInk = kit.Color(theme.RGBA{R: 0x14, G: 0x76, B: 0x38, A: 255})
		ct.LinkInk = kit.Color(theme.RGBA{R: 0x09, G: 0x4D, B: 0x9C, A: 255})
		ct.ErrorTint = ct.ErrorInk.Alpha(0.08)
		ct.WarnTint = ct.WarnIcon.Alpha(0.10)
		ct.SuccessTint = ct.SuccessInk.Alpha(0.10)

		ct.DiffAddRGBA = theme.RGBA{R: 0x58, G: 0x7C, B: 0x0C, A: 33}
		ct.DiffAddInRGBA = theme.RGBA{R: 0x58, G: 0x7C, B: 0x0C, A: 66}
		ct.DiffDelRGBA = theme.RGBA{R: 0xAD, G: 0x07, B: 0x07, A: 28}
		ct.DiffDelInRGBA = theme.RGBA{R: 0xAD, G: 0x07, B: 0x07, A: 56}
		ct.DiffAddBG = kit.Color(ct.DiffAddRGBA)
		ct.DiffAddInlineBG = kit.Color(ct.DiffAddInRGBA)
		ct.DiffDelBG = kit.Color(ct.DiffDelRGBA)
		ct.DiffDelInlineBG = kit.Color(ct.DiffDelInRGBA)
		ct.DiffAddInk = ct.SuccessInk
		ct.DiffDelInk = ct.ErrorInk

		ct.HoverBG = fgBase.Alpha(0.05)
		ct.ActiveBG = fgBase.Alpha(0.09)
		ct.SubtleFill = fgBase.Alpha(0.04)
		ct.DisabledFill = fgBase.Alpha(0.12)
		ct.PrimaryFill = kit.Color(theme.RGBA{R: 0x17, G: 0x17, B: 0x17, A: 255})
		ct.PrimaryOnFill = kit.Color(theme.RGBA{R: 0xFA, G: 0xFA, B: 0xFA, A: 255})
		ct.PrimaryHoverFill = kit.Color(theme.RGBA{R: 0x2A, G: 0x2A, B: 0x2A, A: 255})
		ct.SecondaryFill = kit.Color(theme.RGBA{R: 0xF2, G: 0xF2, B: 0xF2, A: 255})
		ct.SecondaryHoverFill = kit.Color(theme.RGBA{R: 0xE6, G: 0xE6, B: 0xE6, A: 255})
		ct.SelectionBG = kit.Color(theme.RGBA{R: 0x09, G: 0x69, B: 0xDA, A: 255}).Alpha(0.22)
		ct.QuestionHeaderBG = fgBase.Alpha(0.05)
		ct.QuestionBorder = fgBase.Alpha(0.24)
		ct.UnreadInk = ct.LinkInk
		return ct
	}

	fgBase := kit.Color(theme.RGBA{R: 0xF0, G: 0xF0, B: 0xF0, A: 255})
	canvasRGBA, trayRGBA, sheetRGBA, codeRGBA, composerRGBA, securityRGBA, popoverRGBA, inlineCodeRGBA, userBubbleRGBA, noticeRGBA :=
		resolveDarkChatSurfaces(p)
	ct.CanvasRGBA = canvasRGBA
	ct.CanvasBG = kit.Color(canvasRGBA)
	ct.TrayBG = kit.Color(trayRGBA)
	ct.SheetBG = kit.Color(sheetRGBA)
	ct.CodeBG = kit.Color(codeRGBA)
	ct.ComposerBG = kit.Color(composerRGBA)
	ct.SecurityBG = kit.Color(securityRGBA)
	ct.PopoverBG = kit.Color(popoverRGBA)
	ct.InlineCodeBG = kit.Color(inlineCodeRGBA)
	ct.UserBubbleBG = kit.Color(userBubbleRGBA)
	ct.NoticeBG = kit.Color(noticeRGBA)

	ct.BodyInk = kit.Color(theme.RGBA{R: 0xD6, G: 0xD6, B: 0xD6, A: 255})
	ct.StrongInk = kit.Color(theme.RGBA{R: 0xEC, G: 0xEC, B: 0xEC, A: 255})
	ct.MutedInk = kit.Color(theme.RGBA{R: 0x96, G: 0x96, B: 0x96, A: 255})
	ct.HintInk = kit.Color(theme.RGBA{R: 0x7A, G: 0x7A, B: 0x7A, A: 255})
	ct.FgBase = fgBase

	ct.HairlineSubtle = fgBase.Alpha(0.07)
	ct.HairlineDefault = fgBase.Alpha(0.10)
	ct.HairlineComposer = fgBase.Alpha(0.12)
	ct.HairlineStrong = fgBase.Alpha(0.16)
	ct.InlineCodeBorder = fgBase.Alpha(0.08)
	ct.FocusRing = fgBase.Alpha(0.45)

	ct.ErrorInk = kit.Color(theme.RGBA{R: 0xFF, G: 0x65, B: 0x68, A: 255})
	ct.WarnInk = kit.Color(theme.RGBA{R: 0xEA, G: 0xB3, B: 0x08, A: 255})
	ct.WarnIcon = kit.Color(theme.RGBA{R: 0xEA, G: 0xB3, B: 0x08, A: 255})
	ct.SuccessInk = kit.Color(theme.RGBA{R: 0x86, G: 0xEF, B: 0xAC, A: 255})
	ct.LinkInk = kit.Color(theme.RGBA{R: 0x78, G: 0xB0, B: 0xF6, A: 255})
	ct.ErrorTint = ct.ErrorInk.Alpha(0.10)
	ct.WarnTint = ct.WarnIcon.Alpha(0.12)
	ct.SuccessTint = ct.SuccessInk.Alpha(0.12)

	ct.DiffAddRGBA = theme.RGBA{R: 0x81, G: 0xB8, B: 0x8B, A: 41}
	ct.DiffAddInRGBA = theme.RGBA{R: 0x81, G: 0xB8, B: 0x8B, A: 77}
	ct.DiffDelRGBA = theme.RGBA{R: 0xC7, G: 0x4E, B: 0x39, A: 46}
	ct.DiffDelInRGBA = theme.RGBA{R: 0xC7, G: 0x4E, B: 0x39, A: 82}
	ct.DiffAddBG = kit.Color(ct.DiffAddRGBA)
	ct.DiffAddInlineBG = kit.Color(ct.DiffAddInRGBA)
	ct.DiffDelBG = kit.Color(ct.DiffDelRGBA)
	ct.DiffDelInlineBG = kit.Color(ct.DiffDelInRGBA)
	ct.DiffAddInk = ct.SuccessInk
	ct.DiffDelInk = ct.ErrorInk

	ct.HoverBG = fgBase.Alpha(0.07)
	ct.ActiveBG = fgBase.Alpha(0.12)
	ct.SubtleFill = fgBase.Alpha(0.05)
	ct.DisabledFill = fgBase.Alpha(0.12)
	ct.PrimaryFill = kit.Color(theme.RGBA{R: 0xEC, G: 0xEC, B: 0xEC, A: 255})
	ct.PrimaryOnFill = kit.Color(theme.RGBA{R: 0x14, G: 0x14, B: 0x14, A: 255})
	ct.PrimaryHoverFill = kit.Color(theme.RGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 255})
	ct.SecondaryFill = kit.Color(theme.RGBA{R: 0x2E, G: 0x2E, B: 0x2E, A: 255})
	ct.SecondaryHoverFill = kit.Color(theme.RGBA{R: 0x38, G: 0x38, B: 0x38, A: 255})
	ct.SelectionBG = kit.Color(theme.RGBA{R: 0x44, G: 0x93, B: 0xF8, A: 255}).Alpha(0.32)
	ct.QuestionHeaderBG = fgBase.Alpha(0.06)
	ct.QuestionBorder = fgBase.Alpha(0.24)
	ct.UnreadInk = ct.LinkInk
	return ct
}

func resolveDarkChatSurfaces(
	p theme.DerivedPalette,
) (canvas, tray, sheet, code, composer, security, popover, inlineCode, userBubble, notice theme.RGBA) {
	bg := p.Raw.Background.Solid()
	isNeutralDark := bg.R == bg.G && bg.G == bg.B && bg.R <= 0x1C
	isDefaultDark := p.Raw.ID == "" || p.Raw.ID == theme.CampbellThemeID || p.Raw.ID == theme.DarkThemeID || isNeutralDark
	if isDefaultDark {
		return theme.RGBA{R: 0x1C, G: 0x1C, B: 0x1C, A: 255},
			theme.RGBA{R: 0x21, G: 0x21, B: 0x21, A: 255},
			theme.RGBA{R: 0x22, G: 0x22, B: 0x22, A: 255},
			theme.RGBA{R: 0x23, G: 0x23, B: 0x23, A: 255},
			theme.RGBA{R: 0x24, G: 0x24, B: 0x24, A: 255},
			theme.RGBA{R: 0x25, G: 0x25, B: 0x25, A: 255},
			theme.RGBA{R: 0x26, G: 0x26, B: 0x26, A: 255},
			theme.RGBA{R: 0x28, G: 0x28, B: 0x28, A: 255},
			theme.RGBA{R: 0x2A, G: 0x2A, B: 0x2A, A: 255},
			theme.RGBA{R: 0x30, G: 0x30, B: 0x30, A: 255}
	}
	fg := p.Raw.Foreground.Solid()
	if fg.R == 0 && fg.G == 0 && fg.B == 0 {
		fg = theme.RGBA{R: 0xF0, G: 0xF0, B: 0xF0, A: 255}
	}
	canvas = theme.Blend(bg, theme.WithOpacity(fg, 5))
	tray = theme.Blend(canvas, theme.WithOpacity(fg, 2))
	sheet = theme.Blend(canvas, theme.WithOpacity(fg, 3))
	code = theme.Blend(canvas, theme.WithOpacity(fg, 3))
	composer = theme.Blend(canvas, theme.WithOpacity(fg, 4))
	security = theme.Blend(canvas, theme.WithOpacity(fg, 4))
	popover = theme.Blend(canvas, theme.WithOpacity(fg, 5))
	inlineCode = theme.Blend(canvas, theme.WithOpacity(fg, 6))
	userBubble = theme.Blend(canvas, theme.WithOpacity(fg, 7))
	notice = theme.Blend(canvas, theme.WithOpacity(fg, 10))
	return canvas, tray, sheet, code, composer, security, popover, inlineCode, userBubble, notice
}

func (ct chatTokens) focusRingAttr() s.Attr {
	return s.FocusVisible(s.Shadow(s.BoxShadow{
		Spread: 1.5,
		Color:  ct.FocusRing,
	}))
}

func (ct chatTokens) focusBorderAttr() s.Attr {
	return s.FocusVisible(s.BorderColor(ct.FocusRing))
}

func (ct chatTokens) popoverShadowAttr() s.Attr {
	black := kit.Color(theme.RGBA{R: 0x00, G: 0x00, B: 0x00, A: 255})
	if ct.IsLight {
		return s.Shadow(s.BoxShadow{Y: 6, Blur: 20, Color: black.Alpha(0.14)})
	}
	return s.Shadow(s.BoxShadow{Y: 8, Blur: 24, Color: black.Alpha(0.42)})
}

func (ct chatTokens) composerShadowAttr() s.Attr {
	black := kit.Color(theme.RGBA{R: 0x00, G: 0x00, B: 0x00, A: 255})
	if ct.IsLight {
		return s.Shadow(s.BoxShadow{Y: 1, Blur: 2, Color: black.Alpha(0.05)})
	}
	return s.Shadow(s.BoxShadow{Y: 1, Blur: 2, Color: black.Alpha(0.18)})
}

func (ct chatTokens) popoverCardStyle(width, maxWidth float32) []s.Attr {
	attrs := make([]s.Attr, 0, 8)
	attrs = append(attrs,
		s.Background(ct.PopoverBG),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(ct.HairlineDefault),
		s.Radius(ChatRadiusLG),
		ct.popoverShadowAttr(),
	)
	if width > 0 {
		attrs = append(attrs, s.Width(width))
	}
	if maxWidth > 0 {
		attrs = append(attrs, s.MaxWidth(maxWidth))
	}
	return attrs
}

func (ct chatTokens) sansStyle(size float32, weight s.Weight) s.Attr {
	if size <= 0 {
		size = ct.UISize
	}
	if weight <= 0 {
		weight = s.Regular
	}
	attrs := make([]s.Attr, 0, 3)
	if ct.UIFontFamily != "" {
		attrs = append(attrs, s.Font(ct.UIFontFamily))
	}
	attrs = append(attrs, s.FontSize(size), s.FontWeight(weight))
	return s.Of(attrs...)
}

func (ct chatTokens) tabularSansStyle(size float32, weight s.Weight) s.Attr {
	return s.Of(ct.sansStyle(size, weight), kit.TabularStyle())
}

func (ct chatTokens) monoStyle(size float32) s.Attr {
	if size <= 0 {
		size = ct.CodeSize
	}
	fam := strings.TrimSpace(ct.MonoFontFamily)
	if fam == "" {
		fam = "Cascadia Mono"
	}
	return s.Of(
		s.Font(fam),
		s.FontSize(size),
		s.FontFeatures(kit.TabularFeature),
	)
}

func (ct chatTokens) diffCountColors() (s.Color, s.Color) {
	return ct.DiffAddInk, ct.DiffDelInk
}

func (ct chatTokens) diffPalette() theme.DiffPalette {
	return theme.DiffPalette{
		AddedLine:     ct.DiffAddRGBA,
		AddedInline:   ct.DiffAddInRGBA,
		RemovedLine:   ct.DiffDelRGBA,
		RemovedInline: ct.DiffDelInRGBA,
	}
}

func (ct chatTokens) statusTextColor(kind string) s.Color {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "error", "danger", "destructive", "failed":
		return ct.ErrorInk
	case "warn", "warning", "caution":
		return ct.WarnInk
	case "success", "ok", "done", "tip":
		return ct.SuccessInk
	case "info", "link", "note":
		return ct.LinkInk
	default:
		return ct.MutedInk
	}
}

func (ct chatTokens) statusIconColor(kind string) s.Color {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "warn", "warning", "caution":
		return ct.WarnIcon
	default:
		return ct.statusTextColor(kind)
	}
}

func (ct chatTokens) statusTintColor(kind string) s.Color {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "error", "danger", "destructive", "failed":
		return ct.ErrorTint
	case "warn", "warning", "caution":
		return ct.WarnTint
	case "success", "ok", "done", "tip":
		return ct.SuccessTint
	case "info", "link", "note":
		return ct.LinkInk.Alpha(0.10)
	default:
		return ct.SubtleFill
	}
}

func (ct chatTokens) scaled(px float32) float32 {
	return px * ct.ScaleFactor
}

func chatSansAttrs(ct chatTokens, size float32, weight s.Weight) s.Attr {
	return ct.sansStyle(size, weight)
}

func chatMonoAttrs(ct chatTokens, size float32) s.Attr {
	return ct.monoStyle(size)
}
