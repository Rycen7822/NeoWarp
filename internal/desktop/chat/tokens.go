package chat

import (
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Chat corner radius scale aligned to NeoWarp's Factory Precision kit ladder
// (2 / 3 / 4 / 6px), reserving ChatRadiusPill strictly for <=8px status dots.
const (
	ComposerRadius      float32 = kit.RadiusLG
	ComposerInnerRadius float32 = kit.RadiusMD
	ChatRadiusXS        float32 = kit.RadiusXS
	ChatRadiusSM        float32 = kit.RadiusSM
	ChatRadiusMD        float32 = kit.RadiusMD
	ChatRadiusLG        float32 = kit.RadiusLG
	ChatRadiusXL        float32 = kit.RadiusLG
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

	FocusRing s.Color

	ErrorInk    s.Color
	WarnInk     s.Color
	WarnIcon    s.Color
	SuccessInk  s.Color
	LinkInk     s.Color
	ErrorTint   s.Color
	WarnTint    s.Color
	SuccessTint s.Color

	DiffAddRGBA   theme.RGBA
	DiffAddInRGBA theme.RGBA
	DiffDelRGBA   theme.RGBA
	DiffDelInRGBA theme.RGBA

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
	QuestionHeaderBG   s.Color
	QuestionBorder     s.Color
	SheetScrimBG       s.Color
	LightboxScrimBG    s.Color
	UnreadInk          s.Color
}

var chatBlack = chatRGB(0x00, 0x00, 0x00)

func chatRGBA(r, g, b uint8) theme.RGBA {
	return theme.RGBA{R: r, G: g, B: b, A: 255}
}

func chatRGB(r, g, b uint8) s.Color {
	return kit.Color(chatRGBA(r, g, b))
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

	base := t.UIFont.Size
	ct := chatTokens{
		Tokens:          t,
		IsLight:         p.Raw.IsLight,
		FontScale:       clamped,
		ScaleFactor:     factor,
		UIFontFamily:    t.UIFont.Family,
		MonoFontFamily:  t.TerminalFont.Family,
		BorderWidth:     borderW,
		BodySize:        max(base*factor, 12),
		UISize:          max((base-1)*factor, 12),
		CaptionSize:     max((base-2)*factor, 11.5),
		MicroSize:       max((base-3)*factor, 11),
		CodeSize:        max(base*0.9*factor, 12),
		FindMatchBG:     chatRGB(0xFA, 0xCC, 0x15).Alpha(0.45),
		SheetScrimBG:    chatBlack.Alpha(0.35),
		LightboxScrimBG: chatBlack.Alpha(0.80),
	}

	if p.Raw.IsLight {
		fgBase := chatRGB(0x0A, 0x0A, 0x0A)
		white := chatRGB(0xFF, 0xFF, 0xFF)
		offWhite := chatRGB(0xFA, 0xFA, 0xFA)
		softGray := chatRGB(0xF5, 0xF5, 0xF5)
		ct.CanvasRGBA = chatRGBA(0xFF, 0xFF, 0xFF)
		ct.CanvasBG = white
		ct.SheetBG = white
		ct.ComposerBG = white
		ct.TrayBG = softGray
		ct.CodeBG = offWhite
		ct.InlineCodeBG = softGray
		ct.UserBubbleBG = softGray
		ct.PopoverBG = white
		ct.NoticeBG = white
		ct.SecurityBG = offWhite

		ct.BodyInk = chatRGB(0x27, 0x27, 0x27)
		ct.StrongInk = chatRGB(0x0F, 0x0F, 0x0F)
		ct.MutedInk = chatRGB(0x69, 0x69, 0x69)
		ct.HintInk = chatRGB(0x76, 0x76, 0x76)
		ct.FgBase = fgBase
		ct.HairlineComposer = fgBase.Alpha(0.11)

		ct.ErrorInk = chatRGB(0xE4, 0x00, 0x14)
		ct.WarnInk = chatRGB(0x90, 0x63, 0x06)
		ct.WarnIcon = chatRGB(0xCA, 0x8A, 0x04)
		ct.SuccessInk = chatRGB(0x14, 0x76, 0x38)
		ct.LinkInk = chatRGB(0x09, 0x4D, 0x9C)
		ct.ErrorTint = ct.ErrorInk.Alpha(0.08)
		ct.WarnTint = ct.WarnIcon.Alpha(0.10)
		ct.SuccessTint = ct.SuccessInk.Alpha(0.10)

		ct.DiffAddRGBA = theme.RGBA{R: 0x58, G: 0x7C, B: 0x0C, A: 33}
		ct.DiffAddInRGBA = theme.RGBA{R: 0x58, G: 0x7C, B: 0x0C, A: 66}
		ct.DiffDelRGBA = theme.RGBA{R: 0xAD, G: 0x07, B: 0x07, A: 28}
		ct.DiffDelInRGBA = theme.RGBA{R: 0xAD, G: 0x07, B: 0x07, A: 56}

		ct.HoverBG = fgBase.Alpha(0.05)
		ct.ActiveBG = fgBase.Alpha(0.09)
		ct.SubtleFill = fgBase.Alpha(0.04)
		ct.PrimaryFill = chatRGB(0x17, 0x17, 0x17)
		ct.PrimaryOnFill = offWhite
		ct.PrimaryHoverFill = chatRGB(0x2A, 0x2A, 0x2A)
		ct.SecondaryFill = chatRGB(0xF2, 0xF2, 0xF2)
		ct.SecondaryHoverFill = chatRGB(0xE6, 0xE6, 0xE6)
		ct.SelectionBG = chatRGB(0x09, 0x69, 0xDA).Alpha(0.22)
		ct.QuestionHeaderBG = fgBase.Alpha(0.05)
	} else {
		fgBase := chatRGB(0xF0, 0xF0, 0xF0)
		applyDarkChatSurfaces(&ct, p)

		ct.BodyInk = chatRGB(0xD6, 0xD6, 0xD6)
		ct.StrongInk = chatRGB(0xEC, 0xEC, 0xEC)
		ct.MutedInk = chatRGB(0x96, 0x96, 0x96)
		ct.HintInk = chatRGB(0x88, 0x88, 0x88)
		ct.FgBase = fgBase
		ct.HairlineComposer = fgBase.Alpha(0.12)

		ct.ErrorInk = chatRGB(0xFF, 0x65, 0x68)
		ct.WarnInk = chatRGB(0xEA, 0xB3, 0x08)
		ct.WarnIcon = ct.WarnInk
		ct.SuccessInk = chatRGB(0x86, 0xEF, 0xAC)
		ct.LinkInk = chatRGB(0x78, 0xB0, 0xF6)
		ct.ErrorTint = ct.ErrorInk.Alpha(0.10)
		ct.WarnTint = ct.WarnIcon.Alpha(0.12)
		ct.SuccessTint = ct.SuccessInk.Alpha(0.12)

		ct.DiffAddRGBA = theme.RGBA{R: 0x81, G: 0xB8, B: 0x8B, A: 41}
		ct.DiffAddInRGBA = theme.RGBA{R: 0x81, G: 0xB8, B: 0x8B, A: 77}
		ct.DiffDelRGBA = theme.RGBA{R: 0xC7, G: 0x4E, B: 0x39, A: 46}
		ct.DiffDelInRGBA = theme.RGBA{R: 0xC7, G: 0x4E, B: 0x39, A: 82}

		ct.HoverBG = fgBase.Alpha(0.07)
		ct.ActiveBG = fgBase.Alpha(0.12)
		ct.SubtleFill = fgBase.Alpha(0.05)
		ct.PrimaryFill = chatRGB(0xEC, 0xEC, 0xEC)
		ct.PrimaryOnFill = chatRGB(0x14, 0x14, 0x14)
		ct.PrimaryHoverFill = chatRGB(0xFF, 0xFF, 0xFF)
		ct.SecondaryFill = chatRGB(0x2E, 0x2E, 0x2E)
		ct.SecondaryHoverFill = chatRGB(0x38, 0x38, 0x38)
		ct.SelectionBG = chatRGB(0x44, 0x93, 0xF8).Alpha(0.32)
		ct.QuestionHeaderBG = fgBase.Alpha(0.06)
	}

	ct.HairlineSubtle = ct.FgBase.Alpha(0.07)
	ct.HairlineDefault = ct.FgBase.Alpha(0.10)
	ct.HairlineStrong = ct.FgBase.Alpha(0.16)
	ct.FocusRing = ct.FgBase.Alpha(0.45)
	ct.DisabledFill = ct.FgBase.Alpha(0.12)
	ct.QuestionBorder = ct.FgBase.Alpha(0.24)
	ct.UnreadInk = ct.LinkInk
	return ct
}

func applyDarkChatSurfaces(ct *chatTokens, p theme.DerivedPalette) {
	bg := p.Raw.Background.Solid()
	isNeutralDark := bg.R == bg.G && bg.G == bg.B && bg.R <= 0x1C
	isDefaultDark := p.Raw.ID == "" || p.Raw.ID == theme.CampbellThemeID || p.Raw.ID == theme.DarkThemeID || isNeutralDark
	if isDefaultDark {
		ct.CanvasRGBA = chatRGBA(0x1C, 0x1C, 0x1C)
		ct.CanvasBG = kit.Color(ct.CanvasRGBA)
		ct.TrayBG = chatRGB(0x21, 0x21, 0x21)
		ct.SheetBG = chatRGB(0x22, 0x22, 0x22)
		ct.CodeBG = chatRGB(0x23, 0x23, 0x23)
		ct.ComposerBG = chatRGB(0x24, 0x24, 0x24)
		ct.SecurityBG = chatRGB(0x25, 0x25, 0x25)
		ct.PopoverBG = chatRGB(0x26, 0x26, 0x26)
		ct.InlineCodeBG = chatRGB(0x28, 0x28, 0x28)
		ct.UserBubbleBG = chatRGB(0x2A, 0x2A, 0x2A)
		ct.NoticeBG = chatRGB(0x30, 0x30, 0x30)
		return
	}
	fg := p.Raw.Foreground.Solid()
	if fg.R == 0 && fg.G == 0 && fg.B == 0 {
		fg = chatRGBA(0xF0, 0xF0, 0xF0)
	}
	canvas := theme.Blend(bg, theme.WithOpacity(fg, 5))
	lift := func(pct uint8) s.Color {
		return kit.Color(theme.Blend(canvas, theme.WithOpacity(fg, pct)))
	}
	ct.CanvasRGBA = canvas
	ct.CanvasBG = kit.Color(canvas)
	ct.TrayBG = lift(2)
	ct.SheetBG = lift(3)
	ct.CodeBG = lift(3)
	ct.ComposerBG = lift(4)
	ct.SecurityBG = lift(4)
	ct.PopoverBG = lift(5)
	ct.InlineCodeBG = lift(6)
	ct.UserBubbleBG = lift(7)
	ct.NoticeBG = lift(10)
}

func (ct chatTokens) focusRingAttr() s.Attr {
	return s.FocusVisible(s.Shadow(s.BoxShadow{
		Spread: 1.5,
		Color:  ct.FocusRing,
	}))
}

func (ct chatTokens) popoverShadowAttr() s.Attr {
	if ct.IsLight {
		return s.Shadow(s.BoxShadow{Y: 6, Blur: 20, Color: chatBlack.Alpha(0.14)})
	}
	return s.Shadow(s.BoxShadow{Y: 8, Blur: 24, Color: chatBlack.Alpha(0.42)})
}

func (ct chatTokens) composerShadowAttr() s.Attr {
	return s.Of()
}

func (ct chatTokens) ghostIconButtonStyle(size, radius float32, extra ...s.Attr) []s.Attr {
	attrs := make([]s.Attr, 0, 12+len(extra))
	attrs = append(attrs,
		s.Size(size),
		s.NoShrink(true),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Radius(radius),
		s.Background(s.Transparent),
		s.TextColor(ct.MutedInk),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(ct.HoverBG), s.TextColor(ct.StrongInk)),
		s.Pressed(s.Scale(0.95)),
		kit.ButtonPressMotion(),
		ct.focusRingAttr(),
	)
	return append(attrs, extra...)
}

func (ct chatTokens) popoverCardStyle(width, maxWidth float32) []s.Attr {
	attrs := make([]s.Attr, 0, 8)
	attrs = append(attrs,
		s.Background(ct.PopoverBG),
		s.BorderWidth(ct.BorderWidth),
		s.BorderColor(ct.HairlineStrong),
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

func (ct chatTokens) popoverCardMotionStyle(
	width, maxWidth float32,
	side ui.Side,
	align s.Alignment,
) []s.Attr {
	return append(ct.popoverCardStyle(width, maxWidth), kit.PopoverMotion(side, align))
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
	return ct.SuccessInk, ct.ErrorInk
}

func (ct chatTokens) diffPalette() theme.DiffPalette {
	return theme.DiffPalette{
		AddedLine:     ct.DiffAddRGBA,
		AddedInline:   ct.DiffAddInRGBA,
		RemovedLine:   ct.DiffDelRGBA,
		RemovedInline: ct.DiffDelInRGBA,
	}
}
