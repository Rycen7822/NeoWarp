package livestream

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

const (
	maxPatternBytes      = 1024
	maxAlertPatternBytes = 512
	maxRegexCacheEntries = 128
)

var (
	regexCacheMu sync.Mutex
	regexCache   = make(map[string]*regexp.Regexp)
	regexOrder   []string
)

var knownUnitSuffixes = map[string]struct{}{
	"%": {}, "B": {}, "KB": {}, "kB": {}, "MB": {}, "GB": {}, "TB": {}, "PB": {},
	"KiB": {}, "MiB": {}, "GiB": {}, "TiB": {},
	"ns": {}, "us": {}, "µs": {}, "ms": {}, "s": {}, "m": {}, "h": {},
	"Hz": {}, "kHz": {}, "MHz": {}, "GHz": {},
	"W": {}, "kW": {}, "C": {}, "°C": {}, "F": {},
	"it/s": {}, "s/it": {}, "tok/s": {}, "samples/s": {}, "req/s": {},
	"B/s": {}, "KB/s": {}, "MB/s": {}, "GB/s": {}, "fps": {}, "ops/s": {}, "qps": {},
}

func compileCachedRE2(pattern string, maxBytes int, label string) (*regexp.Regexp, error) {
	if len(pattern) == 0 {
		return nil, fmt.Errorf("%s cannot be empty", label)
	}
	if len(pattern) > maxBytes {
		return nil, fmt.Errorf("%s exceeds %d-byte limit", label, maxBytes)
	}
	regexCacheMu.Lock()
	if re, ok := regexCache[pattern]; ok {
		regexCacheMu.Unlock()
		return re, nil
	}
	regexCacheMu.Unlock()

	compiled, err := regexp.Compile(pattern)
	if err != nil {
		return nil, fmt.Errorf("invalid %s RE2: %w", label, err)
	}

	regexCacheMu.Lock()
	if existing, ok := regexCache[pattern]; ok {
		regexCacheMu.Unlock()
		return existing, nil
	}
	if len(regexOrder) >= maxRegexCacheEntries {
		evict := regexOrder[0]
		regexOrder = regexOrder[1:]
		delete(regexCache, evict)
	}
	regexCache[pattern] = compiled
	regexOrder = append(regexOrder, pattern)
	regexCacheMu.Unlock()
	return compiled, nil
}

type lineParser struct {
	format     string
	re         *regexp.Regexp
	namedIdx   []namedGroup
	alertRE    *regexp.Regexp
	csvHeaders []string
}

type namedGroup struct {
	index int
	name  string
}

func newLineParser(format, pattern, alertPattern string) (*lineParser, error) {
	if format == "" {
		format = "kv"
	}
	format = strings.ToLower(strings.TrimSpace(format))
	lp := &lineParser{format: format}

	switch format {
	case "regex":
		re, err := compileCachedRE2(pattern, maxPatternBytes, "pattern")
		if err != nil {
			return nil, err
		}
		names := re.SubexpNames()
		for i := 1; i < len(names); i++ {
			if names[i] != "" {
				lp.namedIdx = append(lp.namedIdx, namedGroup{index: i, name: names[i]})
			}
		}
		if len(lp.namedIdx) == 0 {
			return nil, errors.New("regex pattern must define at least one named capture group (?P<name>...)")
		}
		lp.re = re
	case "kv", "jsonl", "csv":
	default:
		return nil, fmt.Errorf("unsupported parse format %q", format)
	}

	if alertPattern != "" {
		re, err := compileCachedRE2(alertPattern, maxAlertPatternBytes, "alert_pattern")
		if err != nil {
			return nil, err
		}
		lp.alertRE = re
	}
	return lp, nil
}

func (p *lineParser) Reset() {
	p.csvHeaders = nil
}

func (p *lineParser) MatchAlert(line string) bool {
	return p.alertRE != nil && p.alertRE.MatchString(line)
}

func (p *lineParser) Parse(line string) (map[string]any, bool) {
	if strings.TrimSpace(line) == "" {
		return nil, false
	}
	switch p.format {
	case "regex":
		return p.parseRegex(line)
	case "kv":
		return parseKVLine(line)
	case "jsonl":
		return parseJSONLLine(line)
	case "csv":
		return p.parseCSVLine(line)
	default:
		return nil, false
	}
}

func (p *lineParser) parseRegex(line string) (map[string]any, bool) {
	matches := p.re.FindStringSubmatch(line)
	if matches == nil {
		return nil, false
	}
	out := make(map[string]any, len(p.namedIdx))
	for _, g := range p.namedIdx {
		if g.index >= len(matches) || matches[g.index] == "" {
			continue
		}
		val, _, _ := CoerceValue(matches[g.index])
		out[g.name] = val
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

func parseJSONLLine(line string) (map[string]any, bool) {
	trimmed := strings.TrimSpace(line)
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return nil, false
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(trimmed), &raw); err != nil || len(raw) == 0 {
		return nil, false
	}
	out := make(map[string]any, len(raw))
	flattenJSONMap("", raw, 0, out)
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

func flattenJSONMap(prefix string, src map[string]any, depth int, dst map[string]any) {
	for k, v := range src {
		fullKey := k
		if prefix != "" {
			fullKey = prefix + "." + k
		}
		switch val := v.(type) {
		case float64:
			if !math.IsNaN(val) && !math.IsInf(val, 0) {
				dst[fullKey] = val
			}
		case string:
			coerced, _, _ := CoerceValue(val)
			dst[fullKey] = coerced
		case bool:
			dst[fullKey] = val
		case map[string]any:
			if depth < 2 {
				flattenJSONMap(fullKey, val, depth+1, dst)
			}
		}
	}
}

func (p *lineParser) parseCSVLine(line string) (map[string]any, bool) {
	r := csv.NewReader(strings.NewReader(line))
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	rec, err := r.Read()
	if err != nil || len(rec) == 0 {
		return nil, false
	}
	if len(p.csvHeaders) == 0 {
		hasNonNumeric := false
		for _, cell := range rec {
			if _, _, ok := CoerceValue(cell); !ok {
				hasNonNumeric = true
				break
			}
		}
		if hasNonNumeric {
			p.csvHeaders = make([]string, len(rec))
			for i, cell := range rec {
				name := strings.TrimSpace(cell)
				if name == "" {
					name = fmt.Sprintf("col_%d", i)
				}
				p.csvHeaders[i] = name
			}
			return nil, false
		}
		p.csvHeaders = make([]string, len(rec))
		for i := range rec {
			p.csvHeaders[i] = fmt.Sprintf("col_%d", i)
		}
	}
	out := make(map[string]any, len(rec))
	for i, cell := range rec {
		var key string
		if i < len(p.csvHeaders) {
			key = p.csvHeaders[i]
		} else {
			key = fmt.Sprintf("col_%d", i)
		}
		trimmed := strings.TrimSpace(cell)
		if trimmed == "" {
			continue
		}
		val, _, _ := CoerceValue(trimmed)
		out[key] = val
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

func parseKVLine(line string) (map[string]any, bool) {
	n := len(line)
	out := make(map[string]any)
	for i := 0; i < n; {
		for i < n && !isKVKeyStart(line[i]) {
			i++
		}
		if i >= n {
			break
		}
		if i > 0 && isKVKeyCont(line[i-1]) {
			for i < n && isKVKeyCont(line[i]) {
				i++
			}
			continue
		}
		keyStart := i
		for i < n && isKVKeyCont(line[i]) {
			i++
		}
		key := line[keyStart:i]
		j := i
		for j < n && line[j] == ' ' {
			j++
		}
		if j >= n || (line[j] != '=' && line[j] != ':') {
			continue
		}
		sep := line[j]
		j++
		if sep == ':' {
			if j < n && line[j] == '/' {
				i = j
				continue
			}
			if j < n && line[j] != ' ' && line[j] != '\t' && !isNumericLead(line[j]) {
				i = j
				continue
			}
		}
		for j < n && (line[j] == ' ' || line[j] == '\t') {
			j++
		}
		if j >= n {
			break
		}
		var rawVal string
		if line[j] == '"' || line[j] == '\'' {
			quote := line[j]
			j++
			valStart := j
			for j < n && line[j] != quote {
				if line[j] == '\\' && j+1 < n {
					j += 2
					continue
				}
				j++
			}
			rawVal = line[valStart:j]
			if j < n {
				j++
			}
		} else {
			valStart := j
			for j < n && !isKVValDelim(line[j]) {
				j++
			}
			rawVal = strings.TrimRight(line[valStart:j], ",;|])}")
		}
		i = j
		if rawVal == "" {
			continue
		}
		val, _, _ := CoerceValue(rawVal)
		out[key] = val
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

func isKVKeyStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isKVKeyCont(b byte) bool {
	return isKVKeyStart(b) || (b >= '0' && b <= '9') || b == '-' || b == '.'
}

func isNumericLead(b byte) bool {
	return (b >= '0' && b <= '9') || b == '-' || b == '+' || b == '.'
}

func isKVValDelim(b byte) bool {
	return b == ' ' || b == '\t' || b == ',' || b == ';' || b == '|' || b == ']' || b == ')' || b == '}'
}

// CoerceValue parses numeric strings (including scientific notation, percentages,
// and known telemetry units) into finite float64 while preserving non-numeric strings.
func CoerceValue(raw string) (val any, num float64, isNum bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", 0, false
	}
	if f, ok := parseFiniteFloat(s); ok {
		return f, f, true
	}
	numEnd := scanFloatPrefix(s)
	if numEnd <= 0 || numEnd >= len(s) {
		return s, 0, false
	}
	suffix := strings.TrimSpace(s[numEnd:])
	if _, ok := knownUnitSuffixes[suffix]; !ok {
		return s, 0, false
	}
	if f, ok := parseFiniteFloat(s[:numEnd]); ok {
		return f, f, true
	}
	return s, 0, false
}

func parseFiniteFloat(s string) (float64, bool) {
	if s == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

func scanFloatPrefix(s string) int {
	n := len(s)
	i := 0
	if i < n && (s[i] == '+' || s[i] == '-') {
		i++
	}
	digits := 0
	for i < n && s[i] >= '0' && s[i] <= '9' {
		i++
		digits++
	}
	if i < n && s[i] == '.' {
		i++
		for i < n && s[i] >= '0' && s[i] <= '9' {
			i++
			digits++
		}
	}
	if digits == 0 {
		return 0
	}
	if i < n && (s[i] == 'e' || s[i] == 'E') {
		expStart := i
		i++
		if i < n && (s[i] == '+' || s[i] == '-') {
			i++
		}
		expDigits := 0
		for i < n && s[i] >= '0' && s[i] <= '9' {
			i++
			expDigits++
		}
		if expDigits == 0 {
			i = expStart
		}
	}
	return i
}
