package projects

import (
	"sort"
	"strings"
	"unicode"
)

// DefaultBadgeColor is the neutral fallback badge color matching Orca's palette.
const DefaultBadgeColor = "#737373"

// AutoPalette is the deterministic accent color cycle assigned oldest-first so
// existing projects never drift when new projects are added.
var AutoPalette = []string{
	"#8b5cf6",
	"#ec4899",
	"#ef4444",
	"#f97316",
	"#eab308",
	"#22c55e",
	"#14b8a6",
}

var monogramFillerWords = map[string]struct{}{
	"the": {}, "a": {}, "an": {}, "of": {}, "and": {},
	"js": {}, "ts": {}, "jsx": {}, "tsx": {}, "py": {},
	"rb": {}, "rs": {}, "io": {}, "com": {}, "org": {},
	"net": {}, "dev": {}, "git": {},
}

// SuggestMonogram returns an Orca-aligned deterministic 1- or 2-character badge
// monogram derived from displayName while avoiding collisions in taken.
func SuggestMonogram(displayName string, taken map[string]struct{}) string {
	words := monogramWords(displayName)
	if len(words) == 0 {
		return "?"
	}
	first := words[0]
	rest := words[1:]
	lead := first[0]
	if isSingleCharGlyph(lead) {
		return string(lead)
	}

	used := make(map[string]struct{}, len(taken))
	for k := range taken {
		if norm := strings.ToUpper(strings.TrimSpace(k)); norm != "" {
			used[norm] = struct{}{}
		}
	}

	var candidates []string
	addPair := func(a, b rune) {
		if isSingleCharGlyph(a) || isSingleCharGlyph(b) {
			return
		}
		candidates = append(candidates, string([]rune{a, b}))
	}

	for _, w := range rest {
		addPair(lead, w[0])
	}
	if len(first) > 1 {
		addPair(lead, first[1])
		for _, r := range first[1:] {
			if isLatinConsonant(r) {
				addPair(lead, r)
			}
		}
		for _, r := range first[1:] {
			addPair(lead, r)
		}
	}
	for _, w := range rest {
		if len(w) > 1 {
			addPair(w[0], w[1])
		}
	}
	candidates = append(candidates, string(lead))

	for _, c := range candidates {
		if _, dup := used[c]; !dup {
			return c
		}
	}
	return candidates[0]
}

// NormalizeHexColor validates a 3- or 6-digit hex color string and returns
// its canonical lowercase "#rrggbb" form.
func NormalizeHexColor(raw string) (string, bool) {
	s := strings.TrimPrefix(strings.TrimSpace(raw), "#")
	if len(s) != 3 && len(s) != 6 {
		return "", false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return "", false
		}
	}
	s = strings.ToLower(s)
	if len(s) == 3 {
		s = string([]byte{s[0], s[0], s[1], s[1], s[2], s[2]})
	}
	return "#" + s, true
}

// PickBadgeColor selects the next stable palette color for a newly added project
// based on existing projects ordered oldest-first so prior colors never drift.
func PickBadgeColor(existing []Project) string {
	ordered := append([]Project(nil), existing...)
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].CreatedAt != ordered[j].CreatedAt {
			return ordered[i].CreatedAt < ordered[j].CreatedAt
		}
		return ordered[i].ID < ordered[j].ID
	})

	counts := make(map[string]int, len(AutoPalette))
	for _, p := range ordered {
		if c, ok := NormalizeHexColor(p.BadgeColor); ok && c != DefaultBadgeColor {
			counts[c]++
		}
	}
	bestColor := AutoPalette[0]
	bestCount := counts[bestColor]
	for _, color := range AutoPalette[1:] {
		if counts[color] < bestCount {
			bestColor = color
			bestCount = counts[color]
		}
	}
	return bestColor
}

// AssignDefaultAppearance fills missing monogram letters and badge color using
// oldest-first ordering over existing projects.
func AssignDefaultAppearance(displayName string, existing []Project) (iconKind, iconValue, badgeColor string) {
	if strings.TrimSpace(displayName) == "~" {
		return IconKindLucide, "House", PickBadgeColor(existing)
	}
	taken := make(map[string]struct{}, len(existing))
	for _, p := range existing {
		if p.IconKind == IconKindLetters && strings.TrimSpace(p.IconValue) != "" {
			taken[strings.ToUpper(strings.TrimSpace(p.IconValue))] = struct{}{}
		}
	}
	return IconKindLetters, SuggestMonogram(displayName, taken), PickBadgeColor(existing)
}

func monogramWords(displayName string) [][]rune {
	runes := []rune(strings.TrimSpace(displayName))
	var rawWords [][]rune
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			rawWords = append(rawWords, cur)
			cur = nil
		}
	}

	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if len(cur) > 0 {
			prev := cur[len(cur)-1]
			prevDigit := unicode.IsDigit(prev)
			curDigit := unicode.IsDigit(r)
			if prevDigit != curDigit {
				flush()
			} else if unicode.IsUpper(r) && unicode.IsLower(prev) {
				flush()
			} else if unicode.IsUpper(r) && unicode.IsUpper(prev) && i+1 < len(runes) && unicode.IsLower(runes[i+1]) {
				flush()
			}
		}
		cur = append(cur, unicode.ToUpper(r))
	}
	flush()

	var meaningful [][]rune
	for _, w := range rawWords {
		if _, filler := monogramFillerWords[strings.ToLower(string(w))]; !filler {
			meaningful = append(meaningful, w)
		}
	}
	if len(meaningful) > 0 {
		return meaningful
	}
	return rawWords
}

func isLatinConsonant(r rune) bool {
	if !unicode.Is(unicode.Latin, r) {
		return false
	}
	return !strings.ContainsRune("AEIOUY", unicode.ToUpper(r))
}

func isSingleCharGlyph(r rune) bool {
	if r >= 0xFF01 && r <= 0xFF60 {
		return true
	}
	return unicode.IsLetter(r) && !unicode.Is(unicode.Latin, r)
}
