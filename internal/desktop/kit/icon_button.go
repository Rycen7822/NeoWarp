package kit

import (
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const minIconButtonSize float32 = 26

type IconButtonProps struct {
	Tokens     Tokens
	Label      string
	Tooltip    string
	Active     bool
	Size       float32
	Icon       string
	IconSize   float32
	KeepFocus  bool
	Foreground theme.RGBA
	HoverBg    theme.RGBA
	PressedBg  theme.RGBA
	OnClick    func()
	Content    func()
}

func IconButtonStyle(t Tokens, bg s.Color, fg theme.RGBA, hoverAttrs ...s.Attr) s.Attr {
	t = ResolveTokens(t)
	r := t.Ruler
	p := t.Palette
	hover := make([]s.Attr, 0, len(hoverAttrs)+2)
	hover = append(hover, s.Background(Color(p.Surface2)), s.TextColor(Color(p.TextMain)))
	hover = append(hover, hoverAttrs...)
	return s.Of(
		s.Size(float32(r.IconButtonSize)),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Radius(RadiusSM),
		s.Background(bg),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(s.Transparent),
		s.TextColor(Color(fg)),
		s.Cursor(s.CursorPointer),
		s.Hover(hover...),
		s.Pressed(s.Background(Color(p.Surface3)), s.Scale(0.95)),
		ButtonPressMotion(),
		FocusRing(t),
		s.NoShrink(true),
	)
}

// IconButton renders a focusable square icon button sized to LayoutRuler.IconButtonSize
// (or Props.Size when > 0, clamped to >= 26px) with semantic hover and pressed feedback.
func IconButton(props IconButtonProps) ui.Element {
	t := ResolveTokens(props.Tokens)
	r := t.Ruler
	p := t.Palette

	size := props.Size
	if size <= 0 {
		size = float32(r.IconButtonSize)
	}
	if size < minIconButtonSize {
		size = minIconButtonSize
	}
	bg := s.Transparent
	fg := p.TextSub
	if props.Active {
		bg = Color(p.Surface2)
		fg = p.TextMain
	}
	if props.Foreground.A != 0 {
		fg = props.Foreground
	}
	hoverBg := p.Surface2
	if props.HoverBg.A != 0 {
		hoverBg = props.HoverBg
	}
	pressedBg := p.Surface3
	if props.PressedBg.A != 0 {
		pressedBg = props.PressedBg
	}

	btn := ui.ButtonBase().Style(
		s.Size(size),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Radius(RadiusSM),
		s.Background(bg),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(s.Transparent),
		s.TextColor(Color(fg)),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(Color(hoverBg)), s.TextColor(Color(p.TextMain))),
		s.Pressed(s.Background(Color(pressedBg)), s.Scale(0.95)),
		ButtonPressMotion(),
		FocusRing(t),
		s.NoShrink(true),
	)
	if props.Label != "" {
		btn.Label(props.Label)
	}
	if props.Tooltip != "" {
		btn.Tooltip(props.Tooltip)
	}
	if props.KeepFocus {
		btn.KeepFocus()
	}
	if props.OnClick != nil {
		btn.OnClick(props.OnClick)
	}
	if props.Content != nil {
		btn.Children(props.Content)
	} else if props.Icon != "" {
		iconSz := props.IconSize
		if iconSz <= 0 {
			iconSz = IconSizeControl
		}
		btn.Children(func() {
			icons.Render(props.Icon, iconSz)
		})
	}
	return btn
}

// CloseButton renders a square IconButton at size (defaulting to
// IconButtonStandard when <= 0) with a 16px Close icon.
func CloseButton(t Tokens, label string, size float32, onClick func()) ui.Element {
	if label == "" {
		label = "Close"
	}
	return CloseButtonWithTooltip(t, label, closeButtonTooltip(t, label), size, onClick)
}

func CloseButtonWithTooltip(t Tokens, label, tooltip string, size float32, onClick func()) ui.Element {
	if size <= 0 {
		size = IconButtonStandard
	}
	if label == "" {
		label = "Close"
	}
	if tooltip == "" {
		tooltip = closeButtonTooltip(t, label)
	}
	return IconButton(IconButtonProps{
		Tokens:   t,
		Label:    label,
		Tooltip:  tooltip,
		Size:     size,
		Icon:     icons.Close,
		IconSize: IconSizeControl,
		OnClick:  onClick,
	})
}

var closeTooltipKeys = map[string]i18n.Key{
	"Close":                      i18n.KeyCommonClose,
	"Close (Esc)":                i18n.KeyKitCloseEsc,
	"Close panel":                i18n.KeyKitClosePanel,
	"Close sidebar":              i18n.KeyKitCloseSidebar,
	"Close preview":              i18n.KeyKitClosePreview,
	"Close Git Review":           i18n.KeyKitCloseGitReview,
	"Close Approvals":            i18n.KeyKitCloseApprovals,
	"Close Vibe Research":        i18n.KeyKitCloseVibeResearch,
	"Close view":                 i18n.KeyKitCloseView,
	"Clear search":               i18n.KeySettingsClearSearch,
	"Close add project dialog":   i18n.KeyKitCloseAddProjectDlg,
	"Close new workspace dialog": i18n.KeyKitCloseNewWorkspaceDlg,
	"Close SSH hosts dialog":     i18n.KeyKitCloseSSHHostsDlg,
	"Close new bot wizard":       i18n.KeyKitCloseNewBotWizard,
}

func closeButtonTooltip(t Tokens, label string) string {
	if key, ok := closeTooltipKeys[label]; ok {
		return t.T(key)
	}
	if suffix, ok := strings.CutPrefix(label, "Close pane "); ok {
		return t.Tf(i18n.KeyKitClosePaneS, suffix)
	}
	return label
}
