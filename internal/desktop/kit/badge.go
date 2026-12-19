package kit

import (
	"strconv"

	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// BadgeTone selects semantic surface, border, and foreground colors from
// theme.DerivedPalette for a Badge.
type BadgeTone uint8

const (
	BadgeNeutral BadgeTone = iota
	BadgeMuted
	BadgeAccent
	BadgeSuccess
	BadgeWarning
	BadgeError
	BadgeDiffAdd
	BadgeDiffRemove
)

type BadgeProps struct {
	Tokens     Tokens
	Text       string
	TextFunc   func() string
	Tone       BadgeTone
	Tabular    bool
	RenderIcon func()
	Label      string
}

func badgeColors(p theme.DerivedPalette, tone BadgeTone) (bg, fg theme.RGBA) {
	base := p.Surface2
	switch tone {
	case BadgeMuted:
		return p.Surface2, p.TextSub
	case BadgeAccent:
		accent := p.UIAccentFill()
		bg = theme.WithOpacity(accent, 14)
		fg = theme.ForegroundColorWithMinimumContrast(accent, theme.Blend(base, bg), theme.MinContrastText)
		return bg, fg
	case BadgeSuccess:
		bg = theme.WithOpacity(p.StatusGreen, 16)
		fg = theme.ForegroundColorWithMinimumContrast(p.StatusGreen, theme.Blend(base, bg), theme.MinContrastText)
		return bg, fg
	case BadgeWarning:
		bg = theme.WithOpacity(p.StatusWarning, 16)
		fg = theme.ForegroundColorWithMinimumContrast(p.StatusWarning, theme.Blend(base, bg), theme.MinContrastText)
		return bg, fg
	case BadgeError:
		bg = theme.WithOpacity(p.StatusError, 16)
		fg = theme.ForegroundColorWithMinimumContrast(p.StatusError, theme.Blend(base, bg), theme.MinContrastText)
		return bg, fg
	case BadgeDiffAdd:
		bg = p.Diff.AddedLine
		fg = theme.ForegroundColorWithMinimumContrast(
			p.Raw.ANSI.Normal.Green, theme.Blend(base, bg), theme.MinContrastText,
		)
		return bg, fg
	case BadgeDiffRemove:
		bg = p.Diff.RemovedLine
		fg = theme.ForegroundColorWithMinimumContrast(
			p.Raw.ANSI.Normal.Red, theme.Blend(base, bg), theme.MinContrastText,
		)
		return bg, fg
	default:
		return p.Surface2, p.TextMain
	}
}

// Badge renders a compact token-styled pill with optional leading icon and
// optional OpenType "tnum" tabular numerals.
func Badge(props BadgeProps) ui.Element {
	t := ResolveTokens(props.Tokens)
	r := t.Ruler
	bg, fg := badgeColors(t.Palette, props.Tone)

	el := ui.Row().Style(
		s.Align(s.Center),
		s.Gap(gapSmall(r)),
		s.Padding(2, 6),
		s.Radius(RadiusSM),
		s.Background(Color(bg)),
		s.NoShrink(true),
	)
	if props.Label != "" {
		el.Label(props.Label)
	}
	baseFont := func(sample string) s.Attr {
		return s.Of(
			MonoMicroAttrs(t, sample),
			s.TextColor(Color(fg)),
			s.NoWrap(true),
		)
	}
	el.Children(func() {
		if props.RenderIcon != nil {
			props.RenderIcon()
		}
		if props.TextFunc != nil {
			dynStyle := s.Dynamic(func() s.Attr {
				return baseFont(props.TextFunc())
			})
			if props.Tabular {
				TabularText(props.TextFunc, dynStyle)
			} else {
				ui.Text(props.TextFunc).Style(dynStyle)
			}
			return
		}
		textStyle := baseFont(props.Text)
		if props.Tabular {
			TabularText(props.Text, textStyle)
		} else {
			ui.Text(props.Text).Style(textStyle)
		}
	})
	return el
}

// ShortcutBadge renders a keyboard shortcut chord (e.g. "Ctrl+Shift+P") inside
// a subtle token-styled badge with tabular numerals.
func ShortcutBadge(tokens Tokens, chord string) ui.Element {
	return Badge(BadgeProps{
		Tokens:  tokens,
		Text:    chord,
		Tone:    BadgeMuted,
		Tabular: true,
		Label:   chord,
	})
}

// FormatDiffAddition formats an addition count per ui-tokens.json ("+N").
func FormatDiffAddition(count int) string {
	if count < 0 {
		count = 0
	}
	return "+" + strconv.Itoa(count)
}

// FormatDiffDeletion formats a deletion count using Unicode minus U+2212 per
// ui-tokens.json ("−N").
func FormatDiffDeletion(count int) string {
	if count < 0 {
		count = 0
	}
	return "\u2212" + strconv.Itoa(count)
}

// DiffStatsBadge renders right-pinned "+N −M" diff addition/deletion counters
// with OpenType "tnum" tabular numerals and borderless soft semantic tints.
func DiffStatsBadge(tokens Tokens, added, removed int) ui.Element {
	t := ResolveTokens(tokens)
	p := t.Palette
	base := p.Surface1
	addBg := theme.WithOpacity(p.StatusGreen, 14)
	delBg := theme.WithOpacity(p.StatusError, 14)
	addFg := theme.ForegroundColorWithMinimumContrast(
		p.Raw.ANSI.Normal.Green, theme.Blend(base, addBg), theme.MinContrastText,
	)
	delFg := theme.ForegroundColorWithMinimumContrast(
		p.Raw.ANSI.Normal.Red, theme.Blend(base, delBg), theme.MinContrastText,
	)
	addText := FormatDiffAddition(added)
	delText := FormatDiffDeletion(removed)

	return ui.Row().Style(
		s.Align(s.Center),
		s.Gap(4),
		s.NoShrink(true),
	).Children(func() {
		TabularText(
			addText,
			MonoMicroAttrs(t, addText),
			s.Padding(2, 5),
			s.Radius(RadiusSM),
			s.Background(Color(addBg)),
			s.TextColor(Color(addFg)),
		)
		TabularText(
			delText,
			MonoMicroAttrs(t, delText),
			s.Padding(2, 5),
			s.Radius(RadiusSM),
			s.Background(Color(delBg)),
			s.TextColor(Color(delFg)),
		)
	})
}
