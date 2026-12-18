package diag

import (
	"bytes"
	"encoding/binary"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode/utf16"

	"github.com/Rycen7822/NeoWarp/internal/store/redact"
)

// RedactedPlaceholder replaces redacted secret values in text and env maps.
const RedactedPlaceholder = "[REDACTED]"

const (
	minExplicitSecretLen = 3
	minEnvSecretLen      = 4
)

type patternRule struct {
	re          *regexp.Regexp
	replacement string
	scrubGroup  int
}

var (
	reTypedPlaceholder = regexp.MustCompile(`\[REDACTED(?::[A-Z0-9_]+)?\]`)
	tokenPatternRules  = buildDiagPatternRules()
)

func buildDiagPatternRules() []patternRule {
	src := redact.DefaultPatternRules()
	out := make([]patternRule, 0, len(src))
	for _, r := range src {
		out = append(out, patternRule{
			re:          r.Pattern,
			replacement: reTypedPlaceholder.ReplaceAllString(r.Replacement, RedactedPlaceholder),
			scrubGroup:  r.SecretGroup,
		})
	}
	return out
}

// SecretSanitizer implements Sanitizer by redacting both exact registered
// secret values (in UTF-8 and UTF-16LE encodings) and common token patterns.
type SecretSanitizer struct {
	mu             sync.RWMutex
	disabled       bool
	secrets        map[string]struct{}
	ordered        []string
	customPatterns []*regexp.Regexp
}

var _ Sanitizer = (*SecretSanitizer)(nil)

// NewSecretSanitizer constructs a SecretSanitizer preloaded with any explicit
// secret values.
func NewSecretSanitizer(secrets ...string) *SecretSanitizer {
	s := &SecretSanitizer{
		secrets: make(map[string]struct{}),
	}
	s.RegisterSecrets(secrets...)
	return s
}

// RegisterSecrets adds multiple exact secret values to the sanitizer.
func (s *SecretSanitizer) RegisterSecrets(values ...string) {
	if s == nil || len(values) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for _, v := range values {
		if s.addSecretLocked(v, minExplicitSecretLen) {
			changed = true
		}
	}
	if changed {
		s.rebuildOrderedLocked()
	}
}

// RegisterEnvSecrets scans KEY=VALUE environment entries (e.g. os.Environ) and
// registers the values of sensitive keys so they are redacted everywhere in
// stack traces, crash messages, and minidumps.
func (s *SecretSanitizer) RegisterEnvSecrets(environ []string) {
	if s == nil || len(environ) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for _, kv := range environ {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if IsSensitiveEnvKey(k) {
			if s.addSecretLocked(v, minEnvSecretLen) {
				changed = true
			}
		}
	}
	if changed {
		s.rebuildOrderedLocked()
	}
}

// SetEnabled toggles secret redaction on or off for this sanitizer.
func (s *SecretSanitizer) SetEnabled(enabled bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.disabled = !enabled
	s.mu.Unlock()
}

// Enabled reports whether secret redaction is currently active.
func (s *SecretSanitizer) Enabled() bool {
	if s == nil {
		return true
	}
	s.mu.RLock()
	on := !s.disabled
	s.mu.RUnlock()
	return on
}

// SetCustomPatterns compiles and installs user-defined regex redaction patterns.
// Invalid expressions are skipped; the first compile error is returned.
func (s *SecretSanitizer) SetCustomPatterns(patterns []string) error {
	if s == nil {
		return nil
	}
	compiled := make([]*regexp.Regexp, 0, len(patterns))
	var firstErr error
	for _, raw := range patterns {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		re, err := regexp.Compile(p)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		compiled = append(compiled, re)
	}
	s.mu.Lock()
	s.customPatterns = compiled
	s.mu.Unlock()
	return firstErr
}

func (s *SecretSanitizer) snapshotCustomPatterns() []*regexp.Regexp {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	out := append([]*regexp.Regexp(nil), s.customPatterns...)
	s.mu.RUnlock()
	return out
}

func (s *SecretSanitizer) addSecretLocked(value string, minLen int) bool {
	if len(value) < minLen || value == RedactedPlaceholder {
		return false
	}
	if _, exists := s.secrets[value]; exists {
		return false
	}
	s.secrets[value] = struct{}{}
	return true
}

func sortSecretsDesc(list []string) {
	sort.Slice(list, func(i, j int) bool {
		if len(list[i]) != len(list[j]) {
			return len(list[i]) > len(list[j])
		}
		return list[i] < list[j]
	})
}

func (s *SecretSanitizer) rebuildOrderedLocked() {
	ordered := make([]string, 0, len(s.secrets))
	for v := range s.secrets {
		ordered = append(ordered, v)
	}
	sortSecretsDesc(ordered)
	s.ordered = ordered
}

func (s *SecretSanitizer) snapshotSecrets(extra []string) []string {
	var base []string
	if s != nil {
		s.mu.RLock()
		base = append([]string(nil), s.ordered...)
		s.mu.RUnlock()
	}
	if len(extra) == 0 {
		return base
	}
	seen := make(map[string]struct{}, len(base)+len(extra))
	for _, v := range base {
		seen[v] = struct{}{}
	}
	for _, v := range extra {
		if len(v) < minEnvSecretLen || v == RedactedPlaceholder {
			continue
		}
		if _, ok := seen[v]; !ok {
			seen[v] = struct{}{}
			base = append(base, v)
		}
	}
	sortSecretsDesc(base)
	return base
}

// IsSensitiveEnvKey reports whether an environment variable name likely holds
// credentials, tokens, keys, or session secrets.
func IsSensitiveEnvKey(key string) bool {
	return redact.IsSensitiveEnvKey(key)
}

// EncodeUTF16LE encodes s into little-endian UTF-16 bytes matching Windows
// native environment blocks and wide-character memory buffers.
func EncodeUTF16LE(s string) []byte {
	units := utf16.Encode([]rune(s))
	out := make([]byte, len(units)*2)
	for i, u := range units {
		binary.LittleEndian.PutUint16(out[i*2:], u)
	}
	return out
}

// SanitizeText redacts registered secrets (both UTF-8 and raw UTF-16LE bytes)
// and common token patterns from input.
func (s *SecretSanitizer) SanitizeText(input string) string {
	if s != nil && !s.Enabled() {
		return input
	}
	out := sanitizeTextWithSecrets(input, s.snapshotSecrets(nil))
	for _, re := range s.snapshotCustomPatterns() {
		out = re.ReplaceAllString(out, RedactedPlaceholder)
	}
	return out
}

func sanitizeTextWithSecrets(input string, secrets []string) string {
	if input == "" {
		return ""
	}
	out := input
	for _, sec := range secrets {
		if strings.Contains(out, sec) {
			out = strings.ReplaceAll(out, sec, RedactedPlaceholder)
		}
		u16 := string(EncodeUTF16LE(sec))
		if len(u16) > 0 && strings.Contains(out, u16) {
			out = strings.ReplaceAll(out, u16, RedactedPlaceholder)
		}
	}
	for _, rule := range tokenPatternRules {
		out = rule.re.ReplaceAllString(out, rule.replacement)
	}
	return out
}

// SanitizeBytes returns a redacted copy of data, scrubbing exact registered
// secrets and common token patterns in both UTF-8 and UTF-16LE encodings.
func (s *SecretSanitizer) SanitizeBytes(data []byte) []byte {
	if s != nil && !s.Enabled() {
		if len(data) == 0 {
			return nil
		}
		return append([]byte(nil), data...)
	}
	out := sanitizeBytesWithSecrets(data, s.snapshotSecrets(nil))
	for _, re := range s.snapshotCustomPatterns() {
		out = re.ReplaceAll(out, []byte(RedactedPlaceholder))
	}
	return out
}

func sanitizeBytesWithSecrets(data []byte, secrets []string) []byte {
	if len(data) == 0 {
		return nil
	}
	out := append([]byte(nil), data...)
	placeholderUTF8 := []byte(RedactedPlaceholder)
	placeholderUTF16 := EncodeUTF16LE(RedactedPlaceholder)

	for _, sec := range secrets {
		utf8Needle := []byte(sec)
		if bytes.Contains(out, utf8Needle) {
			out = bytes.ReplaceAll(out, utf8Needle, placeholderUTF8)
		}
		u16Needle := EncodeUTF16LE(sec)
		if len(u16Needle) > 0 && bytes.Contains(out, u16Needle) {
			out = bytes.ReplaceAll(out, u16Needle, placeholderUTF16)
		}
	}

	for _, rule := range tokenPatternRules {
		out = rule.re.ReplaceAll(out, []byte(rule.replacement))
	}

	scrubUTF16LEPatternsInPlace(out)
	return out
}

// ScrubBytesInPlace overwrites registered secrets and common token patterns in
// data (both UTF-8 and UTF-16LE) without altering len(data), keeping fixed-RVA
// binary formats such as Windows minidumps structurally valid.
// It returns the number of redacted spans.
func (s *SecretSanitizer) ScrubBytesInPlace(data []byte, extraSecrets ...string) int {
	if len(data) == 0 {
		return 0
	}
	secrets := s.snapshotSecrets(extraSecrets)
	hits := 0

	for _, sec := range secrets {
		hits += overwriteAll(data, []byte(sec), fillUTF8Star)
		hits += overwriteAll(data, EncodeUTF16LE(sec), fillUTF16LEStar)
	}

	for _, rule := range tokenPatternRules {
		matches := rule.re.FindAllSubmatchIndex(data, -1)
		for _, m := range matches {
			start, end := matchSpan(m, rule.scrubGroup)
			if start >= 0 && end > start {
				fillByte(data[start:end], '*')
				hits++
			}
		}
	}

	hits += scrubUTF16LEPatternsInPlace(data)
	return hits
}

func sanitizeEnvWithSecrets(env map[string]string, secrets []string) map[string]string {
	if env == nil {
		return nil
	}
	out := make(map[string]string, len(env))
	for k, v := range env {
		if IsSensitiveEnvKey(k) {
			out[k] = RedactedPlaceholder
			continue
		}
		out[k] = sanitizeTextWithSecrets(v, secrets)
	}
	return out
}

// SanitizeReport returns a sanitized copy of report with Sanitized set to true.
// Sensitive values found in report.Environment are also redacted from Message,
// StackTrace, Module, MinidumpPath, and other text fields.
func (s *SecretSanitizer) SanitizeReport(report CrashReport) CrashReport {
	return s.sanitizeReportWithExtra(report, nil)
}

func (s *SecretSanitizer) sanitizeReportWithExtra(report CrashReport, extraSecrets []string) CrashReport {
	extra := append([]string(nil), extraSecrets...)
	extra = append(extra, extractSensitiveValuesFromMap(report.Environment)...)
	secrets := s.snapshotSecrets(extra)

	out := report
	out.AppVersion = sanitizeTextWithSecrets(report.AppVersion, secrets)
	out.OS = sanitizeTextWithSecrets(report.OS, secrets)
	out.Arch = sanitizeTextWithSecrets(report.Arch, secrets)
	out.Message = sanitizeTextWithSecrets(report.Message, secrets)
	out.StackTrace = sanitizeTextWithSecrets(report.StackTrace, secrets)
	out.Module = sanitizeTextWithSecrets(report.Module, secrets)
	out.MinidumpPath = sanitizeTextWithSecrets(report.MinidumpPath, secrets)
	out.Environment = sanitizeEnvWithSecrets(report.Environment, secrets)
	out.Sanitized = true
	return out
}

func extractSensitiveValuesFromMap(env map[string]string) []string {
	if len(env) == 0 {
		return nil
	}
	var vals []string
	for k, v := range env {
		if IsSensitiveEnvKey(k) && len(v) >= minEnvSecretLen && v != RedactedPlaceholder {
			vals = append(vals, v)
		}
	}
	return vals
}

func extractSensitiveValuesFromEnviron(environ []string) []string {
	if len(environ) == 0 {
		return nil
	}
	var vals []string
	for _, kv := range environ {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if IsSensitiveEnvKey(k) && len(v) >= minEnvSecretLen && v != RedactedPlaceholder {
			vals = append(vals, v)
		}
	}
	return vals
}

func fillUTF8Star(buf []byte) {
	fillByte(buf, '*')
}

func overwriteAll(data, needle []byte, fill func([]byte)) int {
	if len(needle) == 0 || len(data) < len(needle) {
		return 0
	}
	hits := 0
	offset := 0
	for offset <= len(data)-len(needle) {
		idx := bytes.Index(data[offset:], needle)
		if idx < 0 {
			break
		}
		pos := offset + idx
		fill(data[pos : pos+len(needle)])
		hits++
		offset = pos + len(needle)
	}
	return hits
}

func scrubUTF16LEPatternsInPlace(data []byte) int {
	if len(data) < 16 {
		return 0
	}
	hits := 0
	for align := 0; align <= 1; align++ {
		i := align
		for i+1 < len(data) {
			if !isPrintableUTF16LEASCII(data[i], data[i+1]) {
				i += 2
				continue
			}
			runStart := i
			for i+1 < len(data) && isPrintableUTF16LEASCII(data[i], data[i+1]) {
				i += 2
			}
			charLen := (i - runStart) / 2
			if charLen < 8 {
				continue
			}
			ascii := make([]byte, charLen)
			for c := 0; c < charLen; c++ {
				ascii[c] = data[runStart+c*2]
			}
			for _, rule := range tokenPatternRules {
				matches := rule.re.FindAllSubmatchIndex(ascii, -1)
				for _, m := range matches {
					start, end := matchSpan(m, rule.scrubGroup)
					if start >= 0 && end > start {
						bStart := runStart + start*2
						bEnd := runStart + end*2
						fillUTF16LEStar(data[bStart:bEnd])
						hits++
					}
				}
			}
		}
	}
	return hits
}

func isPrintableUTF16LEASCII(lo, hi byte) bool {
	if hi != 0 {
		return false
	}
	return (lo >= 0x20 && lo <= 0x7E) || lo == '\t' || lo == '\n' || lo == '\r'
}

func matchSpan(indices []int, group int) (int, int) {
	if group < 0 || group*2+1 >= len(indices) {
		return -1, -1
	}
	return indices[group*2], indices[group*2+1]
}

func fillByte(dst []byte, b byte) {
	for i := range dst {
		dst[i] = b
	}
}

func fillUTF16LEStar(dst []byte) {
	for i := 0; i+1 < len(dst); i += 2 {
		dst[i] = '*'
		dst[i+1] = 0x00
	}
	if len(dst)%2 == 1 {
		dst[len(dst)-1] = '*'
	}
}
