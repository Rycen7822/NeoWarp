package kit

import (
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const ellipsisPrefix = "\u2026"

// ElidePathStart shortens path from the start so the result fits within
// maxRunes while preserving the trailing filename and as many parent directory
// segments as fit (supporting both '/' and '\\' separators).
func ElidePathStart(path string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(path)
	total := len(runes)
	if total <= maxRunes {
		return path
	}
	if maxRunes == 1 {
		return ellipsisPrefix
	}

	// Prefer breaking at the earliest directory separator that preserves at
	// least one trailing non-separator rune and fits within maxRunes.
	for i := 0; i < total-1; i++ {
		if !isPathSep(runes[i]) {
			continue
		}
		if 1+(total-i) <= maxRunes && hasNonSepAfter(runes, i) {
			return ellipsisPrefix + string(runes[i:])
		}
	}

	// If even the trailing segment with its separator is too wide, preserve
	// the trailing characters of the filename.
	keep := maxRunes - 1
	return ellipsisPrefix + string(runes[total-keep:])
}

// ElidePathStartWidth shortens path from the start so measure(result) <= maxW.
// When measure is nil, rune count is used as the width metric.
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

	// Binary search the longest trailing rune suffix that fits within maxW.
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

// PanelHeaderProps configures a fixed 34px panel header with a start-elided
// title/path slot and a right-pinned actions/stats slot.
type PanelHeaderProps struct {
	Tokens Tokens

	// Title and Path populate the primary header slot. Functional variants
	// take precedence over static strings when provided.
	Title     string
	TitleFunc func() string
	Path      string
	PathFunc  func() string
	// PathMaxRunes optionally applies ElidePathStart before rendering in
	// addition to native MyGo TruncateStart pixel elision.
	PathMaxRunes int

	// Leading renders an optional left-pinned icon or chevron control.
	Leading func()
	// Actions renders the right-pinned stats and action button slot.
	Actions func()

	// Elevated selects Surface2 (e.g. diff card headers) instead of Surface1.
	Elevated         bool
	HideBottomBorder bool
	Label            string
}

// PanelHeader renders a fixed 34px header aligned with theme.LayoutRuler
// containing a shrinking/start-elided title or file path on the left and a
// non-shrinking right-pinned actions/stats slot.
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
		s.Padding(0, gapMedium(r)),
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

		// Primary title / start-elided path slot: grows and clips cleanly
		// without ever pushing right-pinned actions out of view.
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
