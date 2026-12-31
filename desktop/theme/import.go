package theme

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

var ErrInvalidTheme = errors.New("theme: invalid custom theme")

type ImportResult struct {
	Input    ThemeInput
	Palette  DerivedPalette
	Warnings []string
}

// CustomThemeEntry represents a validated custom theme plugin discovered in <dataDir>/themes/*.json.
type CustomThemeEntry struct {
	ID       string
	Name     string
	Path     string
	IsLight  bool
	Input    ThemeInput
	Palette  DerivedPalette
	Warnings []string
}

var unsupportedVisualKeys = map[string]string{
	"background_image":         "background images are not supported in solid-theme mode",
	"background_image_path":    "background images are not supported in solid-theme mode",
	"background_image_opacity": "background image opacity is not supported in solid-theme mode",
	"blur":                     "background blur is not supported in solid-theme mode",
	"background_blur":          "background blur is not supported in solid-theme mode",
	"window_blur":              "window blur is not supported in solid-theme mode",
	"blur_radius":              "blur radius is not supported in solid-theme mode",
	"opacity":                  "window transparency is not supported in solid-theme mode",
	"window_opacity":           "window transparency is not supported in solid-theme mode",
	"background_opacity":       "background opacity is not supported in solid-theme mode",
	"vibrancy":                 "vibrancy effects are not supported in solid-theme mode",
	"acrylic":                  "acrylic effects are not supported in solid-theme mode",
	"mica":                     "mica effects are not supported in solid-theme mode",
	"glass":                    "glass effects are not supported in solid-theme mode",
	"frosted":                  "frosted glass effects are not supported in solid-theme mode",
}

// ParseHex parses a leading-'#' sRGB color (#RGB, #RGBA, #RRGGBB, or #RRGGBBAA).
func ParseHex(raw string) (RGBA, error) {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "#") {
		return RGBA{}, fmt.Errorf("%w: color %q must start with '#'", ErrInvalidTheme, raw)
	}
	hex := s[1:]
	var nibbles [8]uint8
	if len(hex) != 3 && len(hex) != 4 && len(hex) != 6 && len(hex) != 8 {
		return RGBA{}, fmt.Errorf("%w: invalid hex color %q", ErrInvalidTheme, raw)
	}
	for i := 0; i < len(hex); i++ {
		d, ok := hexNibble(hex[i])
		if !ok {
			return RGBA{}, fmt.Errorf("%w: invalid hex color %q", ErrInvalidTheme, raw)
		}
		nibbles[i] = d
	}
	switch len(hex) {
	case 3:
		return RGB(nibbles[0]*17, nibbles[1]*17, nibbles[2]*17), nil
	case 4:
		return RGBA{R: nibbles[0] * 17, G: nibbles[1] * 17, B: nibbles[2] * 17, A: nibbles[3] * 17}, nil
	case 6:
		return RGB(nibbles[0]<<4|nibbles[1], nibbles[2]<<4|nibbles[3], nibbles[4]<<4|nibbles[5]), nil
	default:
		return RGBA{
			R: nibbles[0]<<4 | nibbles[1],
			G: nibbles[2]<<4 | nibbles[3],
			B: nibbles[4]<<4 | nibbles[5],
			A: nibbles[6]<<4 | nibbles[7],
		}, nil
	}
}

func hexNibble(ch byte) (uint8, bool) {
	switch {
	case ch >= '0' && ch <= '9':
		return ch - '0', true
	case ch >= 'a' && ch <= 'f':
		return ch - 'a' + 10, true
	case ch >= 'A' && ch <= 'F':
		return ch - 'A' + 10, true
	default:
		return 0, false
	}
}

func ImportThemeFile(path string) (ImportResult, error) {
	if strings.TrimSpace(path) == "" {
		return ImportResult{}, fmt.Errorf("%w: empty theme path", ErrInvalidTheme)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ImportResult{}, fmt.Errorf("%w: read %s: %w", ErrInvalidTheme, path, err)
	}
	return ImportTheme(data, filepath.Base(path))
}

// DiscoverCustomThemes scans <dataDir>/themes/*.json and validates each theme via ImportThemeFile.
// Malformed theme files are skipped and reported in the returned error without discarding valid themes.
func DiscoverCustomThemes(dataDir string) ([]CustomThemeEntry, error) {
	trimmed := strings.TrimSpace(dataDir)
	if trimmed == "" {
		return nil, nil
	}
	themesDir := filepath.Join(trimmed, "themes")
	entries, err := os.ReadDir(themesDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("theme: read custom themes dir %s: %w", themesDir, err)
	}

	byID := make(map[string]CustomThemeEntry)
	var errs []error
	for _, entry := range entries {
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".json") {
			continue
		}
		fullPath := filepath.Join(themesDir, entry.Name())
		info, lerr := os.Lstat(fullPath)
		if lerr != nil || info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		res, ierr := ImportThemeFile(fullPath)
		if ierr != nil {
			errs = append(errs, fmt.Errorf("theme: discover %s: %w", entry.Name(), ierr))
			continue
		}
		byID[res.Input.ID] = CustomThemeEntry{
			ID:       res.Input.ID,
			Name:     res.Input.Name,
			Path:     fullPath,
			IsLight:  res.Input.IsLight,
			Input:    res.Input,
			Palette:  res.Palette,
			Warnings: res.Warnings,
		}
	}

	if len(byID) == 0 {
		return nil, errors.Join(errs...)
	}
	out := make([]CustomThemeEntry, 0, len(byID))
	for _, item := range byID {
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		ni := strings.ToLower(out[i].Name)
		nj := strings.ToLower(out[j].Name)
		if ni != nj {
			return ni < nj
		}
		if out[i].ID != out[j].ID {
			return out[i].ID < out[j].ID
		}
		return out[i].Path < out[j].Path
	})
	return out, errors.Join(errs...)
}

type themeHeaderProbe struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
}

func probeCustomThemeID(data []byte, sourceName string) (string, bool) {
	trimmed := bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	trimmed = bytes.TrimSpace(trimmed)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return "", false
	}
	var hdr themeHeaderProbe
	if err := json.Unmarshal(trimmed, &hdr); err != nil {
		return "", false
	}
	if id := strings.TrimSpace(hdr.ID); id != "" {
		return normalizeThemeID(id), true
	}
	name := strings.TrimSpace(hdr.Name)
	if name == "" {
		name = strings.TrimSpace(hdr.DisplayName)
	}
	if name == "" {
		name = deriveThemeNameFromSource(sourceName)
	}
	return slugifyThemeID(name), true
}

func findCustomThemeByID(dataDir, targetID string) (CustomThemeEntry, bool) {
	trimmed := strings.TrimSpace(dataDir)
	if trimmed == "" || targetID == "" {
		return CustomThemeEntry{}, false
	}
	themesDir := filepath.Join(trimmed, "themes")
	entries, err := os.ReadDir(themesDir)
	if err != nil {
		return CustomThemeEntry{}, false
	}
	var matched CustomThemeEntry
	found := false
	for _, entry := range entries {
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".json") {
			continue
		}
		fullPath := filepath.Join(themesDir, entry.Name())
		info, lerr := os.Lstat(fullPath)
		if lerr != nil || info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		data, rerr := os.ReadFile(fullPath)
		if rerr != nil {
			continue
		}
		if cid, ok := probeCustomThemeID(data, entry.Name()); ok && cid != targetID {
			continue
		}
		res, ierr := ImportTheme(data, entry.Name())
		if ierr != nil || res.Input.ID != targetID {
			continue
		}
		matched = CustomThemeEntry{
			ID:       res.Input.ID,
			Name:     res.Input.Name,
			Path:     fullPath,
			IsLight:  res.Input.IsLight,
			Input:    res.Input,
			Palette:  res.Palette,
			Warnings: res.Warnings,
		}
		found = true
	}
	return matched, found
}

// ImportTheme parses JSON or simple YAML custom solid themes without external dependencies.
// Unsupported background image, blur, or transparency keys are ignored with warnings.
func ImportTheme(data []byte, sourceName string) (ImportResult, error) {
	trimmed := bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	trimmed = bytes.TrimSpace(trimmed)
	if len(trimmed) == 0 {
		return ImportResult{}, fmt.Errorf("%w: empty theme document", ErrInvalidTheme)
	}

	var doc map[string]any
	var err error
	if trimmed[0] == '{' {
		doc, err = parseThemeJSON(trimmed)
	} else {
		doc, err = parseSimpleYAML(string(trimmed))
	}
	if err != nil {
		return ImportResult{}, err
	}
	return buildImportedTheme(doc, sourceName)
}

func parseThemeJSON(data []byte) (map[string]any, error) {
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("%w: parse json: %w", ErrInvalidTheme, err)
	}
	doc, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: json root must be an object", ErrInvalidTheme)
	}
	return doc, nil
}

type yamlFrame struct {
	indent int
	target map[string]any
}

func parseSimpleYAML(src string) (map[string]any, error) {
	root := make(map[string]any)
	stack := []yamlFrame{{indent: -1, target: root}}
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")

	for idx, rawLine := range lines {
		lineNum := idx + 1
		if strings.TrimSpace(rawLine) == "" {
			continue
		}
		trimmedLeft := strings.TrimLeft(rawLine, " ")
		if strings.HasPrefix(trimmedLeft, "\t") {
			return nil, fmt.Errorf("%w: yaml line %d: tab indentation is not supported", ErrInvalidTheme, lineNum)
		}
		if strings.HasPrefix(trimmedLeft, "#") {
			continue
		}
		if trimmedLeft == "---" || trimmedLeft == "..." {
			continue
		}
		indent := len(rawLine) - len(trimmedLeft)

		colonIdx := findYAMLKeySeparator(trimmedLeft)
		if colonIdx <= 0 {
			return nil, fmt.Errorf("%w: yaml line %d: expected key: value", ErrInvalidTheme, lineNum)
		}
		key := strings.TrimSpace(trimmedLeft[:colonIdx])
		key = unquoteYAMLKey(key)
		if key == "" {
			return nil, fmt.Errorf("%w: yaml line %d: empty key", ErrInvalidTheme, lineNum)
		}
		valPart := strings.TrimSpace(trimmedLeft[colonIdx+1:])

		for len(stack) > 1 && indent <= stack[len(stack)-1].indent {
			stack = stack[:len(stack)-1]
		}
		parent := stack[len(stack)-1].target

		if valPart == "" || strings.HasPrefix(valPart, "#") && !isHexColorToken(valPart) {
			child := make(map[string]any)
			parent[key] = child
			stack = append(stack, yamlFrame{indent: indent, target: child})
			continue
		}

		val, err := parseYAMLScalar(valPart, lineNum)
		if err != nil {
			return nil, err
		}
		parent[key] = val
	}

	if len(root) == 0 {
		return nil, fmt.Errorf("%w: empty yaml theme mapping", ErrInvalidTheme)
	}
	return root, nil
}

func findYAMLKeySeparator(line string) int {
	inSingle, inDouble := false, false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		switch {
		case ch == '\'' && !inDouble:
			inSingle = !inSingle
		case ch == '"' && !inSingle:
			inDouble = !inDouble
		case ch == ':' && !inSingle && !inDouble:
			if i+1 == len(line) || line[i+1] == ' ' || line[i+1] == '\t' {
				return i
			}
		}
	}
	return -1
}

func unquoteYAMLKey(key string) string {
	if len(key) >= 2 && ((key[0] == '\'' && key[len(key)-1] == '\'') || (key[0] == '"' && key[len(key)-1] == '"')) {
		return key[1 : len(key)-1]
	}
	return key
}

func isHexColorToken(s string) bool {
	if !strings.HasPrefix(s, "#") {
		return false
	}
	token := s
	if sp := strings.IndexAny(s, " \t"); sp >= 0 {
		token = s[:sp]
	}
	_, err := ParseHex(token)
	return err == nil
}

func parseYAMLScalar(raw string, lineNum int) (any, error) {
	s := strings.TrimSpace(raw)
	if len(s) == 0 {
		return nil, nil
	}
	if s[0] == '\'' {
		end := findSingleQuotedEnd(s)
		if end < 0 {
			return nil, fmt.Errorf("%w: yaml line %d: unterminated single-quoted string", ErrInvalidTheme, lineNum)
		}
		rest := strings.TrimSpace(s[end+1:])
		if rest != "" && !strings.HasPrefix(rest, "#") {
			return nil, fmt.Errorf("%w: yaml line %d: unexpected trailing token %q", ErrInvalidTheme, lineNum, rest)
		}
		return strings.ReplaceAll(s[1:end], "''", "'"), nil
	}
	if s[0] == '"' {
		end := findDoubleQuotedEnd(s)
		if end < 0 {
			return nil, fmt.Errorf("%w: yaml line %d: unterminated double-quoted string", ErrInvalidTheme, lineNum)
		}
		rest := strings.TrimSpace(s[end+1:])
		if rest != "" && !strings.HasPrefix(rest, "#") {
			return nil, fmt.Errorf("%w: yaml line %d: unexpected trailing token %q", ErrInvalidTheme, lineNum, rest)
		}
		unq, err := strconv.Unquote(s[:end+1])
		if err != nil {
			return nil, fmt.Errorf("%w: yaml line %d: %w", ErrInvalidTheme, lineNum, err)
		}
		return unq, nil
	}

	s = stripUnquotedYAMLComment(s)
	lower := strings.ToLower(s)
	switch lower {
	case "", "null", "~":
		return nil, nil
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	return s, nil
}

func findSingleQuotedEnd(s string) int {
	for i := 1; i < len(s); i++ {
		if s[i] == '\'' {
			if i+1 < len(s) && s[i+1] == '\'' {
				i++
				continue
			}
			return i
		}
	}
	return -1
}

func findDoubleQuotedEnd(s string) int {
	escaped := false
	for i := 1; i < len(s); i++ {
		if escaped {
			escaped = false
			continue
		}
		if s[i] == '\\' {
			escaped = true
			continue
		}
		if s[i] == '"' {
			return i
		}
	}
	return -1
}

func stripUnquotedYAMLComment(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] == '#' && i > 0 && (s[i-1] == ' ' || s[i-1] == '\t') {
			return strings.TrimSpace(s[:i])
		}
	}
	return strings.TrimSpace(s)
}

func buildImportedTheme(doc map[string]any, sourceName string) (ImportResult, error) {
	var warnings []string

	norm := make(map[string]any, len(doc))
	keys := make([]string, 0, len(doc))
	for k := range doc {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, rawKey := range keys {
		lk := strings.ToLower(strings.TrimSpace(rawKey))
		val := doc[rawKey]
		if reason, unsupported := unsupportedVisualKeys[lk]; unsupported {
			if !isEmptyUnsupportedValue(val) {
				warnings = append(warnings, fmt.Sprintf("ignored unsupported key %q: %s", rawKey, reason))
			}
			continue
		}
		norm[lk] = val
	}

	bg, bgWarn, err := parseRequiredSolidColor(norm, "background")
	if err != nil {
		return ImportResult{}, err
	}
	warnings = append(warnings, bgWarn...)

	fg, fgWarn, err := parseRequiredSolidColor(norm, "foreground")
	if err != nil {
		return ImportResult{}, err
	}
	warnings = append(warnings, fgWarn...)

	accent, accentWarn, err := parseRequiredSolidColor(norm, "accent")
	if err != nil {
		return ImportResult{}, err
	}
	warnings = append(warnings, accentWarn...)

	cursor, err := parseOptionalColor(norm, "cursor")
	if err != nil {
		return ImportResult{}, err
	}

	isLight, err := parseThemeLightness(norm, bg)
	if err != nil {
		return ImportResult{}, err
	}

	name := extractString(norm, "name")
	if name == "" {
		name = extractString(norm, "display_name")
	}
	if name == "" {
		name = deriveThemeNameFromSource(sourceName)
	}

	id := extractString(norm, "id")
	if id == "" {
		id = slugifyThemeID(name)
	} else {
		id = normalizeThemeID(id)
	}

	ansi, ansiWarn, err := parseImportedANSI(norm, isLight)
	if err != nil {
		return ImportResult{}, err
	}
	warnings = append(warnings, ansiWarn...)

	input := ThemeInput{
		ID:         id,
		Name:       name,
		IsLight:    isLight,
		Background: bg,
		Foreground: fg,
		Accent:     accent,
		Cursor:     cursor,
		ANSI:       ansi,
	}
	return ImportResult{
		Input:    input,
		Palette:  Derive(input),
		Warnings: warnings,
	}, nil
}

func isEmptyUnsupportedValue(v any) bool {
	if v == nil {
		return true
	}
	switch x := v.(type) {
	case bool:
		return !x
	case string:
		return strings.TrimSpace(x) == ""
	case map[string]any:
		return len(x) == 0
	default:
		return false
	}
}

func parseRequiredSolidColor(doc map[string]any, field string) (RGBA, []string, error) {
	raw, ok := doc[field]
	if !ok || raw == nil {
		return RGBA{}, nil, fmt.Errorf("%w: missing required field %q", ErrInvalidTheme, field)
	}
	var warnings []string
	var hexStr string
	switch v := raw.(type) {
	case string:
		hexStr = v
	case map[string]any:
		stop, stopName := extractGradientSolidStop(v)
		if stop == "" {
			return RGBA{}, nil, fmt.Errorf(
				"%w: field %q must be a hex color string", ErrInvalidTheme, field,
			)
		}
		hexStr = stop
		warnings = append(warnings, fmt.Sprintf(
			"simplified gradient %q using %q stop %s: solid themes only",
			field, stopName, strings.ToUpper(strings.TrimSpace(stop)),
		))
	default:
		return RGBA{}, nil, fmt.Errorf("%w: field %q must be a hex color string", ErrInvalidTheme, field)
	}

	col, err := ParseHex(hexStr)
	if err != nil {
		return RGBA{}, nil, fmt.Errorf("%w: field %q: %w", ErrInvalidTheme, field, err)
	}
	if col.A == 0 {
		return RGBA{}, nil, fmt.Errorf("%w: field %q cannot be fully transparent", ErrInvalidTheme, field)
	}
	if col.A < 255 {
		warnings = append(warnings, fmt.Sprintf(
			"ignored alpha channel on %q (%s): solid themes force opaque base colors",
			field, col.HexRGBA(),
		))
		col = col.Solid()
	}
	return col, warnings, nil
}

func extractGradientSolidStop(m map[string]any) (string, string) {
	for _, stopKey := range []string{"top", "left", "start", "from", "bottom", "right", "end", "to"} {
		for k, v := range m {
			if strings.EqualFold(k, stopKey) {
				if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
					return s, stopKey
				}
			}
		}
	}
	return "", ""
}

func parseOptionalColor(doc map[string]any, field string) (RGBA, error) {
	raw, ok := doc[field]
	if !ok || raw == nil {
		return RGBA{}, nil
	}
	if m, isMap := raw.(map[string]any); isMap && len(m) == 0 {
		return RGBA{}, nil
	}
	s, ok := raw.(string)
	if !ok {
		return RGBA{}, fmt.Errorf("%w: field %q must be a hex color string or null", ErrInvalidTheme, field)
	}
	if strings.TrimSpace(s) == "" {
		return RGBA{}, nil
	}
	col, err := ParseHex(s)
	if err != nil {
		return RGBA{}, fmt.Errorf("%w: field %q: %w", ErrInvalidTheme, field, err)
	}
	return col, nil
}

func parseThemeLightness(doc map[string]any, bg RGBA) (bool, error) {
	if raw, ok := doc["details"]; ok && raw != nil {
		if m, isMap := raw.(map[string]any); isMap && len(m) == 0 {
			raw = nil
		}
		if raw != nil {
			s, isStr := raw.(string)
			if !isStr {
				return false, fmt.Errorf("%w: field \"details\" must be \"darker\" or \"lighter\"", ErrInvalidTheme)
			}
			switch strings.ToLower(strings.TrimSpace(s)) {
			case "lighter", "light":
				return true, nil
			case "darker", "dark":
				return false, nil
			default:
				return false, fmt.Errorf(
					"%w: unsupported details value %q (expected \"darker\" or \"lighter\")",
					ErrInvalidTheme, s,
				)
			}
		}
	}
	if raw, ok := doc["is_light"]; ok && raw != nil {
		switch b := raw.(type) {
		case bool:
			return b, nil
		case string:
			parsed, err := strconv.ParseBool(strings.TrimSpace(b))
			if err != nil {
				return false, fmt.Errorf("%w: invalid is_light value %q", ErrInvalidTheme, b)
			}
			return parsed, nil
		default:
			return false, fmt.Errorf("%w: field \"is_light\" must be boolean", ErrInvalidTheme)
		}
	}
	return RelativeLuminance(bg.Solid()) > DiffLightLuminanceThreshold, nil
}

func parseImportedANSI(doc map[string]any, isLight bool) (Ansi16, []string, error) {
	fallback := CampbellInput().ANSI
	if isLight {
		fallback = LightInput().ANSI
	}

	rawANSI, ok := doc["terminal_colors"]
	if !ok || rawANSI == nil {
		rawANSI, ok = doc["ansi"]
	}
	if !ok || rawANSI == nil {
		return fallback, []string{"terminal_colors omitted: using built-in ANSI 16 fallback"}, nil
	}
	ansiMap, ok := rawANSI.(map[string]any)
	if !ok {
		return Ansi16{}, nil, fmt.Errorf("%w: terminal_colors must be a mapping", ErrInvalidTheme)
	}
	if len(ansiMap) == 0 {
		return fallback, []string{"terminal_colors empty: using built-in ANSI 16 fallback"}, nil
	}

	normal, normalMissing, err := parseAnsiBank(ansiMap, "normal", fallback.Normal)
	if err != nil {
		return Ansi16{}, nil, err
	}
	bright, brightMissing, err := parseAnsiBank(ansiMap, "bright", fallback.Bright)
	if err != nil {
		return Ansi16{}, nil, err
	}

	var warnings []string
	if normalMissing > 0 || brightMissing > 0 {
		warnings = append(warnings, fmt.Sprintf(
			"filled %d omitted ANSI color slot(s) from built-in defaults",
			normalMissing+brightMissing,
		))
	}
	return Ansi16{Normal: normal, Bright: bright}, warnings, nil
}

func parseAnsiBank(parent map[string]any, bankName string, fallback Ansi8) (Ansi8, int, error) {
	rawBank, ok := lookupCaseInsensitive(parent, bankName)
	if !ok || rawBank == nil {
		return fallback, 8, nil
	}
	bankMap, ok := rawBank.(map[string]any)
	if !ok {
		return Ansi8{}, 0, fmt.Errorf("%w: terminal_colors.%s must be a mapping", ErrInvalidTheme, bankName)
	}

	out := fallback
	missing := 0
	slots := []struct {
		name string
		dst  *RGBA
	}{
		{"black", &out.Black},
		{"red", &out.Red},
		{"green", &out.Green},
		{"yellow", &out.Yellow},
		{"blue", &out.Blue},
		{"magenta", &out.Magenta},
		{"cyan", &out.Cyan},
		{"white", &out.White},
	}
	for _, slot := range slots {
		rawVal, exists := lookupCaseInsensitive(bankMap, slot.name)
		if !exists || rawVal == nil {
			missing++
			continue
		}
		s, isStr := rawVal.(string)
		if !isStr {
			return Ansi8{}, 0, fmt.Errorf(
				"%w: terminal_colors.%s.%s must be a hex color string",
				ErrInvalidTheme, bankName, slot.name,
			)
		}
		col, err := ParseHex(s)
		if err != nil {
			return Ansi8{}, 0, fmt.Errorf(
				"%w: terminal_colors.%s.%s: %w",
				ErrInvalidTheme, bankName, slot.name, err,
			)
		}
		*slot.dst = col.Solid()
	}
	return out, missing, nil
}

func lookupCaseInsensitive(m map[string]any, key string) (any, bool) {
	for k, v := range m {
		if strings.EqualFold(strings.TrimSpace(k), key) {
			return v, true
		}
	}
	return nil, false
}

func extractString(doc map[string]any, key string) string {
	raw, ok := doc[key]
	if !ok || raw == nil {
		return ""
	}
	s, ok := raw.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(s)
}

func deriveThemeNameFromSource(sourceName string) string {
	base := strings.TrimSpace(filepath.Base(sourceName))
	if base == "" || base == "." || base == string(filepath.Separator) {
		return "Imported Theme"
	}
	ext := filepath.Ext(base)
	stem := strings.TrimSpace(strings.TrimSuffix(base, ext))
	if stem == "" {
		return "Imported Theme"
	}
	return stem
}

func slugifyThemeID(name string) string {
	var b strings.Builder
	lastUnderscore := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastUnderscore = false
			continue
		}
		if !lastUnderscore && b.Len() > 0 {
			b.WriteByte('_')
			lastUnderscore = true
		}
	}
	id := strings.Trim(b.String(), "_")
	if id == "" {
		return "imported_theme"
	}
	return id
}
