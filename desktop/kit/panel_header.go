package kit

import (
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const ellipsisPrefix = "\u2026"

// ElidePathStart shortens path from the start to <= maxRunes, preserving the filename and trailing segments.
func ElidePathStart(path string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if len(path) <= maxRunes {
		return path
	}
	if maxRunes == 1 {
		return ellipsisPrefix
	}
	if IsASCII(path) {
		total := len(path)
		for i := 0; i < total-1; i++ {
			if path[i] != '/' && path[i] != '\\' {
				continue
			}
			if 1+(total-i) <= maxRunes {
				hasNonSep := false
				for j := i + 1; j < total; j++ {
					if path[j] != '/' && path[j] != '\\' {
						hasNonSep = true
						break
					}
				}
				if hasNonSep {
					return ellipsisPrefix + path[i:]
				}
			}
		}
		keep := maxRunes - 1
		return ellipsisPrefix + path[total-keep:]
	}
	runes := []rune(path)
	total := len(runes)
	if total <= maxRunes {
		return path
	}

	for i := 0; i < total-1; i++ {
		if !isPathSep(runes[i]) {
			continue
		}
		if 1+(total-i) <= maxRunes && hasNonSepAfter(runes, i) {
			return ellipsisPrefix + string(runes[i:])
		}
	}

	keep := maxRunes - 1
	return ellipsisPrefix + string(runes[total-keep:])
}

// ElidePathStartWidth shortens path from the start so measure(result) <= maxW (defaults to rune count).
func ElidePathStartWidth(path string, maxW float32, measure func(string) float32) string {
	if maxW <= 0 {
		return ""
	}
	if measure == nil {
		measure = func(str string) float32 {
			return float32(utf8.RuneCountInString(str))
		}
	}
	if measure(path) <= maxW {
		return path
	}
	if measure(ellipsisPrefix) > maxW {
		return ""
	}

	runes := []rune(path)
	total := len(runes)
	for i := 0; i < total-1; i++ {
		if !isPathSep(runes[i]) || !hasNonSepAfter(runes, i) {
			continue
		}
		cand := ellipsisPrefix + string(runes[i:])
		if measure(cand) <= maxW {
			return cand
		}
	}

	lo, hi := 0, total-1
	best := ellipsisPrefix
	for lo <= hi {
		mid := lo + (hi-lo)/2
		cand := ellipsisPrefix + string(runes[total-mid:])
		if measure(cand) <= maxW {
			best = cand
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return best
}

func isPathSep(r rune) bool {
	return r == '/' || r == '\\'
}

func hasNonSepAfter(runes []rune, idx int) bool {
	for i := idx + 1; i < len(runes); i++ {
		if !isPathSep(runes[i]) {
			return true
		}
	}
	return false
}

type PanelHeaderProps struct {
	Tokens Tokens

	// TitleFunc and PathFunc take precedence over static Title and Path when set.
	Title        string
	TitleFunc    func() string
	Path         string
	PathFunc     func() string
	PathMaxRunes int

	Leading func()
	Actions func()

	Elevated         bool
	HideBottomBorder bool
	Label            string
}

func PanelHeader(props PanelHeaderProps) ui.Element {
	t := ResolveTokens(props.Tokens)
	r := t.Ruler
	p := t.Palette

	bg := p.Surface1
	if props.Elevated {
		bg = p.Surface2
	}
	borderBottom := float32(r.PanelSeparatorWidth)
	if props.HideBottomBorder {
		borderBottom = 0
	}

	header := ui.Row().Role(ui.RoleBanner).Style(
		s.Width(s.Fill),
		s.Height(float32(r.PanelHeaderHeight)),
		s.NoShrink(true),
		s.Align(s.Center),
		s.Gap(gapMedium(r)),
		s.Padding(0, 12, 0, 14),
		s.Background(Color(bg)),
		s.BorderWidth(0, 0, borderBottom, 0),
		s.BorderColor(Color(p.Outline)),
	)
	if props.Label != "" {
		header.Label(props.Label)
	}

	header.Children(func() {
		if props.Leading != nil {
			ui.Row().Style(
				s.Align(s.Center),
				s.Gap(gapSmall(r)),
				s.NoShrink(true),
			).Children(props.Leading)
		}

		ui.Row().Style(
			s.Grow(1),
			s.MinWidth(0),
			s.Align(s.Center),
			s.Gap(gapSmall(r)),
			s.Overflow(s.ClipX),
		).Children(func() {
			hasTitle := props.Title != "" || props.TitleFunc != nil
			hasPath := props.Path != "" || props.PathFunc != nil

			if hasTitle {
				titleStyle := s.Of(
					ApplyUIFont(t.UIFont),
					s.FontWeight(s.Medium),
					s.TextColor(Color(p.TextMain)),
					s.SingleLine(true),
				)
				if !hasPath {
					titleStyle = s.Of(titleStyle, s.Grow(1), s.MinWidth(0))
				} else {
					titleStyle = s.Of(titleStyle, s.NoShrink(true))
				}
				if props.TitleFunc != nil {
					ui.Text(props.TitleFunc).Style(titleStyle)
				} else {
					ui.Text(props.Title).Style(titleStyle)
				}
			}

			if hasPath {
				pathColor := p.TextMain
				if hasTitle {
					pathColor = p.TextSub
				}
				pathStyle := s.Of(
					ApplyUIFont(t.UIFont),
					s.TextColor(Color(pathColor)),
					s.SingleLine(true),
					s.Grow(1),
					s.MinWidth(0),
				)
				if props.PathFunc != nil {
					ui.Text(func() string {
						raw := props.PathFunc()
						if props.PathMaxRunes > 0 {
							return ElidePathStart(raw, props.PathMaxRunes)
						}
						return raw
					}).TruncateStart().Style(pathStyle)
				} else {
					display := props.Path
					if props.PathMaxRunes > 0 {
						display = ElidePathStart(display, props.PathMaxRunes)
					}
					ui.Text(display).TruncateStart().Style(pathStyle)
				}
			}
		})

		if props.Actions != nil {
			ui.Row().Style(
				s.Align(s.Center),
				s.Gap(gapSmall(r)),
				s.NoShrink(true),
			).Children(props.Actions)
		}
	})

	return header
}
