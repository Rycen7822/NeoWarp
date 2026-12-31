package kit

import (
	"strconv"
	"sync"

	"github.com/Rycen7822/NeoWarp/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type badgeColorCacheKey struct {
	tone   BadgeTone
	base   theme.RGBA
	fgHint theme.RGBA
	bgHint theme.RGBA
}

type badgeColorPair struct {
	bg theme.RGBA
	fg theme.RGBA
}

type diffStatsColorCacheKey struct {
	surface theme.RGBA
	green   theme.RGBA
	errCol  theme.RGBA
	ansiGrn theme.RGBA
	ansiRed theme.RGBA
}

type diffStatsColors struct {
	addBg s.Color
	delBg s.Color
	addFg s.Color
	delFg s.Color
}

var (
	badgeColorMu      sync.RWMutex
	badgeColorCache   = make(map[badgeColorCacheKey]badgeColorPair, 32)
	diffStatsColorMu  sync.RWMutex
	diffStatsColorMap = make(map[diffStatsColorCacheKey]diffStatsColors, 16)
)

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
	case BadgeNeutral:
		return p.Surface2, p.TextMain
	}
	var key badgeColorCacheKey
	key.tone = tone
	key.base = base
	switch tone {
	case BadgeAccent:
		key.fgHint = p.UIAccentFill()
	case BadgeSuccess:
		key.fgHint = p.StatusGreen
	case BadgeWarning:
		key.fgHint = p.StatusWarning
	case BadgeError:
		key.fgHint = p.StatusError
	case BadgeDiffAdd:
		key.bgHint = p.Diff.AddedLine
		key.fgHint = p.Raw.ANSI.Normal.Green
	case BadgeDiffRemove:
		key.bgHint = p.Diff.RemovedLine
		key.fgHint = p.Raw.ANSI.Normal.Red
	default:
		return p.Surface2, p.TextMain
	}
	badgeColorMu.RLock()
	if cached, ok := badgeColorCache[key]; ok {
		badgeColorMu.RUnlock()
		return cached.bg, cached.fg
	}
	badgeColorMu.RUnlock()

	switch tone {
	case BadgeAccent:
		bg = theme.WithOpacity(key.fgHint, 14)
	case BadgeSuccess, BadgeWarning, BadgeError:
		bg = theme.WithOpacity(key.fgHint, 16)
	case BadgeDiffAdd, BadgeDiffRemove:
		bg = key.bgHint
	}
	fg = theme.ForegroundColorWithMinimumContrast(key.fgHint, theme.Blend(base, bg), theme.MinContrastText)

	badgeColorMu.Lock()
	if len(badgeColorCache) >= fontAttrCacheLimit {
		clear(badgeColorCache)
	}
	badgeColorCache[key] = badgeColorPair{bg: bg, fg: fg}
	badgeColorMu.Unlock()
	return bg, fg
}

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

func ShortcutBadge(tokens Tokens, chord string) ui.Element {
	return Badge(BadgeProps{
		Tokens:  tokens,
		Text:    chord,
		Tone:    BadgeMuted,
		Tabular: true,
		Label:   chord,
	})
}

func FormatDiffAddition(count int) string {
	if count < 0 {
		count = 0
	}
	return "+" + strconv.Itoa(count)
}

// FormatDiffDeletion formats count with Unicode minus U+2212 ("−N").
func FormatDiffDeletion(count int) string {
	if count < 0 {
		count = 0
	}
	return "\u2212" + strconv.Itoa(count)
}

func resolveDiffStatsColors(p theme.DerivedPalette) diffStatsColors {
	key := diffStatsColorCacheKey{
		surface: p.Surface1,
		green:   p.StatusGreen,
		errCol:  p.StatusError,
		ansiGrn: p.Raw.ANSI.Normal.Green,
		ansiRed: p.Raw.ANSI.Normal.Red,
	}
	diffStatsColorMu.RLock()
	if cached, ok := diffStatsColorMap[key]; ok {
		diffStatsColorMu.RUnlock()
		return cached
	}
	diffStatsColorMu.RUnlock()

	addBg := theme.WithOpacity(p.StatusGreen, 14)
	delBg := theme.WithOpacity(p.StatusError, 14)
	addFg := theme.ForegroundColorWithMinimumContrast(
		p.Raw.ANSI.Normal.Green, theme.Blend(p.Surface1, addBg), theme.MinContrastText,
	)
	delFg := theme.ForegroundColorWithMinimumContrast(
		p.Raw.ANSI.Normal.Red, theme.Blend(p.Surface1, delBg), theme.MinContrastText,
	)
	out := diffStatsColors{
		addBg: Color(addBg),
		delBg: Color(delBg),
		addFg: Color(addFg),
		delFg: Color(delFg),
	}
	diffStatsColorMu.Lock()
	if len(diffStatsColorMap) >= fontAttrCacheLimit {
		clear(diffStatsColorMap)
	}
	diffStatsColorMap[key] = out
	diffStatsColorMu.Unlock()
	return out
}

func DiffStatsBadge(tokens Tokens, added, removed int) ui.Element {
	t := ResolveTokens(tokens)
	cols := resolveDiffStatsColors(t.Palette)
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
			s.Background(cols.addBg),
			s.TextColor(cols.addFg),
		)
		TabularText(
			delText,
			MonoMicroAttrs(t, delText),
			s.Padding(2, 5),
			s.Radius(RadiusSM),
			s.Background(cols.delBg),
			s.TextColor(cols.delFg),
		)
	})
}
