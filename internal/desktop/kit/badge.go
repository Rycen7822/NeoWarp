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

// BadgeProps configures a compact pill/chip badge rendered from semantic tokens.
type BadgeProps struct {
	Tokens     Tokens
	Text       string
	TextFunc   func() string
	Tone       BadgeTone
	Tabular    bool
	RenderIcon func()
	Label      string
}

// badgeColors resolves (background, border, foreground) strictly from palette.
func badgeColors(p theme.DerivedPalette, tone BadgeTone) (bg, border, fg theme.RGBA) {
	switch tone {
	case BadgeMuted:
		return p.Surface1, p.Outline, p.TextSub
	case BadgeAccent:
		return p.AccentOverlay, p.Raw.Accent, p.TextMain
	case BadgeSuccess:
		return p.Surface2, p.StatusGreen, p.StatusGreen
	case BadgeWarning:
		return p.Surface2, p.StatusWarning, p.StatusWarning
	case BadgeError:
		return p.Surface2, p.StatusError, p.StatusError
	case BadgeDiffAdd:
		return p.Diff.AddedLine, p.Diff.AddedInline, p.Raw.ANSI.Normal.Green
	case BadgeDiffRemove:
		return p.Diff.RemovedLine, p.Diff.RemovedInline, p.Raw.ANSI.Normal.Red
	default:
		return p.Surface2, p.Outline, p.TextMain
	}
}

// Badge renders a compact token-styled pill with optional leading icon and
// optional OpenType "tnum" tabular numerals.
func Badge(props BadgeProps) ui.Element {
	t := ResolveTokens(props.Tokens)
	r := t.Ruler
	bg, border, fg := badgeColors(t.Palette, props.Tone)
	padV := max(float32(r.ControlRadius)/2, float32(r.PanelSeparatorWidth))
	padH := gapMedium(r)

	el := ui.Row().Style(
		s.Align(s.Center),
		s.Gap(gapSmall(r)),
		s.Padding(padV, padH),
		s.Radius(float32(r.ControlRadius)),
		s.Background(Color(bg)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(Color(border)),
		s.NoShrink(true),
	)
	if props.Label != "" {
		el.Label(props.Label)
	}
	textStyle := s.Of(
		ApplyUIFont(t.UIFont),
		s.FontSize(compactFontSize(t.UIFont)),
		s.TextColor(Color(fg)),
		s.NoWrap(true),
	)
	el.Children(func() {
		if props.RenderIcon != nil {
			props.RenderIcon()
		}
		if props.TextFunc != nil {
			if props.Tabular {
				TabularText(props.TextFunc, textStyle)
			} else {
				ui.Text(props.TextFunc).Style(textStyle)
			}
			return
		}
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
// with OpenType "tnum" tabular numerals and ANSI green/red semantic tokens.
func DiffStatsBadge(tokens Tokens, added, removed int) ui.Element {
	t := ResolveTokens(tokens)
	r := t.Ruler
	p := t.Palette
	padV := max(float32(r.ControlRadius)-float32(r.PanelSeparatorWidth), float32(r.PanelSeparatorWidth))
	padH := gapMedium(r)

	return ui.Row().Style(
		s.Align(s.Center),
		s.Gap(gapMedium(r)),
		s.Padding(padV, padH),
		s.Radius(float32(r.ControlRadius)),
		s.Background(Color(p.Surface1)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(Color(p.Outline)),
		s.NoShrink(true),
	).Children(func() {
		TabularText(
			FormatDiffAddition(added),
			ApplyUIFont(t.UIFont),
			s.TextColor(Color(p.Raw.ANSI.Normal.Green)),
		)
		TabularText(
			FormatDiffDeletion(removed),
			ApplyUIFont(t.UIFont),
			s.TextColor(Color(p.Raw.ANSI.Normal.Red)),
		)
	})
}
