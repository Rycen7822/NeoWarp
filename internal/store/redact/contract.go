// Package redact freezes the NeoWarp pre-persistence secret redaction pipeline
// contract for stdout, stderr, experiment logs, crash dumps, and persisted events.
package redact

import (
	"bytes"
	"context"
	"errors"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Default redaction placeholder and matching thresholds.
const (
	DefaultPlaceholder        = "[REDACTED]"
	DefaultMinSensitiveEnvLen = 4
	DefaultMinGenericEnvLen   = 8
)

// Redaction sentinel errors.
var (
	ErrInvalidSource      = errors.New("redact: invalid redaction source kind")
	ErrInvalidConfig      = errors.New("redact: invalid redaction pipeline config")
	ErrInvalidPatternRule = errors.New("redact: invalid custom pattern rule")
)

// SourceKind identifies which persistence stream is being redacted.
type SourceKind string

const (
	SourceStdout        SourceKind = "stdout"
	SourceStderr        SourceKind = "stderr"
	SourceExperimentLog SourceKind = "experiment_log"
	SourceCrashDump     SourceKind = "crash_dump"
	SourceEvent         SourceKind = "event"
)

// Valid reports whether s is a supported pre-persistence redaction source.
func (s SourceKind) Valid() bool {
	switch s {
	case SourceStdout, SourceStderr, SourceExperimentLog, SourceCrashDump, SourceEvent:
		return true
	}
	return false
}

// PatternCategory classifies what kind of secret matched.
type PatternCategory string

const (
	CategoryEnvValue      PatternCategory = "env_value"
	CategoryToken         PatternCategory = "token"
	CategoryAPIKey        PatternCategory = "api_key"
	CategoryPrivateKey    PatternCategory = "private_key"
	CategoryAuthHeader    PatternCategory = "auth_header"
	CategoryURLCredential PatternCategory = "url_credential"
	CategoryGenericSecret PatternCategory = "generic_secret"
	CategoryCustom        PatternCategory = "custom"
)

// PatternRule defines one regex-based secret detection rule.
// SecretGroup optionally names the 1-based capture group holding only the
// secret value (0 checks the full match) to avoid double-redacting placeholders.
type PatternRule struct {
	Name        string
	Category    PatternCategory
	Pattern     *regexp.Regexp
	Replacement string
	SecretGroup int
}

// AuditStats records non-sensitive redaction telemetry for audit trails.
// It MUST NEVER store raw secret values or substrings.
type AuditStats struct {
	Source          SourceKind     `json:"source"`
	TotalMatches    int            `json:"total_matches"`
	EnvValueMatches int            `json:"env_value_matches"`
	PatternMatches  int            `json:"pattern_matches"`
	MatchesByRule   map[string]int `json:"matches_by_rule,omitempty"`
	BytesScanned    int64          `json:"bytes_scanned"`
	BytesRedacted   int64          `json:"bytes_redacted"`
	UTF8Sanitized   bool           `json:"utf8_sanitized,omitempty"`
}

// BytesResult is the UTF-8-safe redacted byte output paired with audit stats.
type BytesResult struct {
	Data  []byte
	Stats AuditStats
}

// StringResult is the UTF-8-safe redacted string output paired with audit stats.
type StringResult struct {
	Text  string
	Stats AuditStats
}

// Redactor is the mandatory pre-persistence redaction interface used before
// writing stdout/stderr, experiment logs, crash dumps, or SQLite events.
type Redactor interface {
	RedactBytes(ctx context.Context, source SourceKind, input []byte) (BytesResult, error)
	RedactString(ctx context.Context, source SourceKind, input string) (StringResult, error)
	RedactEventFields(ctx context.Context, fields map[string]string) (map[string]string, AuditStats, error)
}

// Config configures a redaction Pipeline.
type Config struct {
	// InjectedEnv maps environment variable names to values injected into a job.
	// Sensitive keys (TOKEN, KEY, SECRET, PASS, AUTH, etc.) are matched automatically.
	InjectedEnv map[string]string
	// RedactAllInjectedEnv also matches non-sensitive env keys meeting MinGenericEnvLen.
	RedactAllInjectedEnv bool
	// ExplicitSecrets lists exact secret values to always redact verbatim.
	ExplicitSecrets []string
	// MinSensitiveEnvLen is the minimum byte length for sensitive env values (default 4).
	MinSensitiveEnvLen int
	// MinGenericEnvLen is the minimum byte length for non-sensitive env values (default 8).
	MinGenericEnvLen int
	// Placeholder overrides DefaultPlaceholder when non-empty.
	Placeholder string
	// DisableDefaultPatterns disables built-in patterns only when explicitly testing custom rules.
	DisableDefaultPatterns bool
	// CustomRules appends extra caller-supplied regex rules.
	CustomRules []PatternRule
}

type envSecretEntry struct {
	ruleName string
	value    []byte
}

// Pipeline is the stdlib UTF-8-safe secret redaction pipeline implementing Redactor.
type Pipeline struct {
	placeholder []byte
	envSecrets  []envSecretEntry
	rules       []PatternRule
}

var _ Redactor = (*Pipeline)(nil)

var defaultPatternRules = []PatternRule{
	{
		Name:        "private_key_pem_block",
		Category:    CategoryPrivateKey,
		Pattern:     regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`),
		Replacement: "[REDACTED:PRIVATE_KEY]",
	},
	{
		Name:     "private_key_pem_truncated",
		Category: CategoryPrivateKey,
		Pattern: regexp.MustCompile(
			`(?m)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[^\r\n]*` +
				`(?:\r?\n(?:[A-Za-z0-9+/=]{16,}|Proc-Type:[^\r\n]*|DEK-Info:[^\r\n]*))*`,
		),
		Replacement: "[REDACTED:PRIVATE_KEY]",
	},
	{
		Name:     "auth_header_digest_json",
		Category: CategoryAuthHeader,
		Pattern: regexp.MustCompile(
			`(?i)("(?:authorization|proxy-authorization)"\s*:\s*"digest\s+)((?:\\.|[^"\\\r\n])+)"`,
		),
		Replacement: `${1}[REDACTED:AUTH_HEADER]"`,
		SecretGroup: 2,
	},
	{
		Name:     "auth_header_digest_escaped_json",
		Category: CategoryAuthHeader,
		Pattern: regexp.MustCompile(
			`(?i)(\\"(?:authorization|proxy-authorization)\\"\s*:\s*\\"digest\s+)` +
				`((?:\\\\\\"|\\\\|\\[^"]|[^"\\\r\n])+)\\"`,
		),
		Replacement: `${1}[REDACTED:AUTH_HEADER]\"`,
		SecretGroup: 2,
	},
	{
		Name:     "auth_header_digest",
		Category: CategoryAuthHeader,
		Pattern: regexp.MustCompile(
			`(?i)\b(authorization|proxy-authorization)(\s*:\s*)(digest)(\s+)([^\r\n]+)`,
		),
		Replacement: "${1}${2}${3}${4}[REDACTED:AUTH_HEADER]",
		SecretGroup: 5,
	},
	{
		Name:     "auth_header_bearer_basic",
		Category: CategoryAuthHeader,
		Pattern: regexp.MustCompile(
			`(?i)(\\?["']?)\b(authorization|proxy-authorization)(\\?["']?\s*:\s*\\?["']?)` +
				`(bearer|basic|token)(\s+)([^\s"';,}\\]+)`,
		),
		Replacement: "${1}${2}${3}${4}${5}[REDACTED:AUTH_HEADER]",
		SecretGroup: 6,
	},
	{
		Name:        "bearer_token",
		Category:    CategoryAuthHeader,
		Pattern:     regexp.MustCompile(`(?i)\b(bearer)([ \t]+)([A-Za-z0-9._~+/=-]{8,})`),
		Replacement: "${1}${2}[REDACTED:AUTH_HEADER]",
		SecretGroup: 3,
	},
	{
		Name:     "api_key_header",
		Category: CategoryAuthHeader,
		Pattern: regexp.MustCompile(
			`(?i)(\\?["']?)\b(x-api-key|api-key|x-auth-token|x-access-token)(\\?["']?\s*:\s*\\?["']?)` +
				`([^\s"';,}\\]+)`,
		),
		Replacement: "${1}${2}${3}[REDACTED:AUTH_HEADER]",
		SecretGroup: 4,
	},
	{
		Name:        "cookie_header_json",
		Category:    CategoryAuthHeader,
		Pattern:     regexp.MustCompile(`(?i)("(?:set-cookie|cookie)"\s*:\s*")((?:\\.|[^"\\\r\n])+)"`),
		Replacement: `${1}[REDACTED:COOKIE]"`,
		SecretGroup: 2,
	},
	{
		Name:     "cookie_header_escaped_json",
		Category: CategoryAuthHeader,
		Pattern: regexp.MustCompile(
			`(?i)(\\"(?:set-cookie|cookie)\\"\s*:\s*\\")((?:\\\\\\"|\\\\|\\[^"]|[^"\\\r\n])+)\\"`,
		),
		Replacement: `${1}[REDACTED:COOKIE]\"`,
		SecretGroup: 2,
	},
	{
		Name:        "cookie_header",
		Category:    CategoryAuthHeader,
		Pattern:     regexp.MustCompile(`(?i)\b(set-cookie|cookie)(\s*:\s*)([^\r\n]+)`),
		Replacement: "${1}${2}[REDACTED:COOKIE]",
		SecretGroup: 3,
	},
	{
		Name:        "github_token",
		Category:    CategoryToken,
		Pattern:     regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9_]{20,}|github_pat_[A-Za-z0-9_]{20,})\b`),
		Replacement: "[REDACTED:GITHUB_TOKEN]",
	},
	{
		Name:        "gitlab_token",
		Category:    CategoryToken,
		Pattern:     regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{8,}\b`),
		Replacement: "[REDACTED:GITLAB_TOKEN]",
	},
	{
		Name:        "huggingface_token",
		Category:    CategoryToken,
		Pattern:     regexp.MustCompile(`\bhf_[A-Za-z0-9]{16,}\b`),
		Replacement: "[REDACTED:HF_TOKEN]",
	},
	{
		Name:     "ai_provider_api_key",
		Category: CategoryAPIKey,
		Pattern: regexp.MustCompile(
			`(?:sk-(?:proj-|ant-api\d+-)[A-Za-z0-9_-]{20,}|\bsk-[A-Za-z0-9_-]{20,}\b)`,
		),
		Replacement: "[REDACTED:API_KEY]",
	},
	{
		Name:        "aws_access_key_id",
		Category:    CategoryAPIKey,
		Pattern:     regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`),
		Replacement: "[REDACTED:AWS_KEY]",
	},
	{
		Name:        "google_api_key",
		Category:    CategoryAPIKey,
		Pattern:     regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`),
		Replacement: "[REDACTED:GOOGLE_API_KEY]",
	},
	{
		Name:        "slack_token",
		Category:    CategoryToken,
		Pattern:     regexp.MustCompile(`\bxox[baprs]-[0-9A-Za-z-]{10,}\b`),
		Replacement: "[REDACTED:SLACK_TOKEN]",
	},
	{
		Name:        "jwt_token",
		Category:    CategoryToken,
		Pattern:     regexp.MustCompile(`eyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`),
		Replacement: "[REDACTED:JWT]",
	},
	{
		Name:        "url_embedded_credentials",
		Category:    CategoryURLCredential,
		Pattern:     regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)([^/\s:@]*):([^/\s@]+)@`),
		Replacement: "${1}[REDACTED:URL_CRED]@",
		SecretGroup: 3,
	},
	{
		Name:     "generic_secret_assignment",
		Category: CategoryGenericSecret,
		Pattern: regexp.MustCompile(
			`(?i)(\\?["']?)\b((?:[A-Za-z0-9_]*[_-])?(?:api[_-]?key|apikey|secret[_-]?key|access[_-]?key|` +
				`signing[_-]?key|access[_-]?token|refresh[_-]?token|session[_-]?token|auth[_-]?token|` +
				`github[_-]?token|gh[_-]?token|gitlab[_-]?token|hf[_-]?token|huggingface[_-]?token|` +
				`client[_-]?secret|private[_-]?key|password|passwd|credential))` +
				`(\\?["']?\s*[:=]\s*\\?["']?)([^\s"';,}\\]{8,})(\\?["']?)`,
		),
		Replacement: "${1}${2}${3}[REDACTED:SECRET]${5}",
		SecretGroup: 4,
	},
}

// DefaultPatternRules returns a copy of the canonical built-in secret
// detection rules shared across the redaction pipeline and crash diagnostics.
func DefaultPatternRules() []PatternRule {
	return append([]PatternRule(nil), defaultPatternRules...)
}

// NewPipeline constructs a validated UTF-8-safe redaction Pipeline.
func NewPipeline(cfg Config) (*Pipeline, error) {
	if cfg.MinSensitiveEnvLen < 0 || cfg.MinGenericEnvLen < 0 {
		return nil, ErrInvalidConfig
	}
	minSensitive := cfg.MinSensitiveEnvLen
	if minSensitive == 0 {
		minSensitive = DefaultMinSensitiveEnvLen
	}
	minGeneric := cfg.MinGenericEnvLen
	if minGeneric == 0 {
		minGeneric = DefaultMinGenericEnvLen
	}
	placeholder := cfg.Placeholder
	if placeholder == "" {
		placeholder = DefaultPlaceholder
	}
	if !utf8.ValidString(placeholder) {
		return nil, ErrInvalidConfig
	}

	seenValues := make(map[string]struct{})
	var envSecrets []envSecretEntry
	addSecret := func(ruleName, raw string, minLen int) {
		if raw == "" || !utf8.ValidString(raw) || len(raw) < minLen {
			return
		}
		if _, dup := seenValues[raw]; dup {
			return
		}
		seenValues[raw] = struct{}{}
		envSecrets = append(envSecrets, envSecretEntry{
			ruleName: ruleName,
			value:    []byte(raw),
		})
	}

	envKeys := make([]string, 0, len(cfg.InjectedEnv))
	for k := range cfg.InjectedEnv {
		envKeys = append(envKeys, k)
	}
	sort.Strings(envKeys)
	for _, k := range envKeys {
		v := cfg.InjectedEnv[k]
		if IsSensitiveEnvKey(k) {
			addSecret("env:"+strings.ToUpper(k), v, minSensitive)
		} else if cfg.RedactAllInjectedEnv {
			addSecret("env:"+strings.ToUpper(k), v, minGeneric)
		}
	}
	for _, s := range cfg.ExplicitSecrets {
		addSecret("explicit_secret", s, minSensitive)
	}

	sort.Slice(envSecrets, func(i, j int) bool {
		if len(envSecrets[i].value) != len(envSecrets[j].value) {
			return len(envSecrets[i].value) > len(envSecrets[j].value)
		}
		return envSecrets[i].ruleName < envSecrets[j].ruleName
	})

	var rules []PatternRule
	if !cfg.DisableDefaultPatterns {
		rules = append(rules, defaultPatternRules...)
	}
	for _, r := range cfg.CustomRules {
		if strings.TrimSpace(r.Name) == "" || r.Pattern == nil || !utf8.ValidString(r.Replacement) {
			return nil, ErrInvalidPatternRule
		}
		if r.Replacement == "" {
			r.Replacement = placeholder
		}
		rules = append(rules, r)
	}

	return &Pipeline{
		placeholder: []byte(placeholder),
		envSecrets:  envSecrets,
		rules:       rules,
	}, nil
}

var sensitiveEnvKeySubstrings = []string{
	"SECRET", "TOKEN", "PASSWORD", "PASSWD", "CREDENTIAL", "AUTH",
	"COOKIE", "SESSION", "DATABASE_URL", "CONN_STR", "WEBHOOK", "CSRF",
	"BEARER", "SIGNATURE", "API_KEY", "APIKEY", "API-KEY",
	"PRIVATE_KEY", "PRIVATE-KEY", "ACCESS_KEY", "ACCESS-KEY",
	"SIGNING_KEY", "SIGNING-KEY",
}

var sensitiveEnvKeyTokens = map[string]struct{}{
	"KEY":     {},
	"PASS":    {},
	"DSN":     {},
	"CERT":    {},
	"PRIVATE": {},
	"JWT":     {},
}

// IsSensitiveEnvKey reports whether an environment variable name is likely to
// hold credentials, tokens, keys, or passwords.
func IsSensitiveEnvKey(key string) bool {
	trimmed := strings.TrimSpace(key)
	if trimmed == "" {
		return false
	}
	upper := strings.ToUpper(trimmed)
	for _, ind := range sensitiveEnvKeySubstrings {
		if strings.Contains(upper, ind) {
			return true
		}
	}
	tokens := splitEnvKeyTokens(trimmed)
	for _, tok := range tokens {
		if _, ok := sensitiveEnvKeyTokens[tok]; ok {
			return true
		}
		if tok == "PWD" && len(tokens) > 1 {
			return true
		}
	}
	return false
}

func splitEnvKeyTokens(s string) []string {
	runes := []rune(s)
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out = append(out, strings.ToUpper(string(cur)))
			cur = cur[:0]
		}
	}
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if len(cur) > 0 && unicode.IsUpper(r) {
			prev := runes[i-1]
			nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
				flush()
			}
		}
		cur = append(cur, r)
	}
	flush()
	return out
}

// RedactBytes sanitizes invalid UTF-8 sequences and redacts all injected env
// values and secret patterns before persistence, returning UTF-8-valid bytes
// and audit stats without recording raw secret material.
func (p *Pipeline) RedactBytes(ctx context.Context, source SourceKind, input []byte) (BytesResult, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return BytesResult{}, err
		}
	}
	if !source.Valid() {
		return BytesResult{}, ErrInvalidSource
	}

	stats := AuditStats{
		Source:        source,
		BytesScanned:  int64(len(input)),
		MatchesByRule: make(map[string]int),
	}
	if len(input) == 0 {
		return BytesResult{Data: []byte{}, Stats: stats}, nil
	}

	work := input
	if !utf8.Valid(work) {
		work = bytes.ToValidUTF8(work, []byte(string(utf8.RuneError)))
		stats.UTF8Sanitized = true
	} else {
		work = append([]byte(nil), work...)
	}

	for _, entry := range p.envSecrets {
		if len(entry.value) == 0 {
			continue
		}
		replaced, count, removedBytes := replaceLiteralRuneSafe(work, entry.value, p.placeholder)
		if count > 0 {
			work = replaced
			stats.EnvValueMatches += count
			stats.TotalMatches += count
			stats.BytesRedacted += removedBytes
			stats.MatchesByRule[entry.ruleName] += count
		}
	}

	for _, rule := range p.rules {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return BytesResult{}, err
			}
		}
		locs := rule.Pattern.FindAllSubmatchIndex(work, -1)
		if len(locs) == 0 {
			continue
		}
		var out bytes.Buffer
		out.Grow(len(work))
		last := 0
		ruleCount := 0
		for _, loc := range locs {
			start, end := loc[0], loc[1]
			if !isRuneBoundary(work, start) || !isRuneBoundary(work, end) {
				continue
			}
			if isAlreadyRedactedMatch(work, loc, rule.SecretGroup, p.placeholder) {
				continue
			}
			out.Write(work[last:start])
			var expanded []byte
			expanded = rule.Pattern.Expand(expanded, []byte(rule.Replacement), work, loc)
			out.Write(expanded)
			last = end
			ruleCount++
			stats.BytesRedacted += int64(end - start)
		}
		if ruleCount > 0 {
			out.Write(work[last:])
			work = out.Bytes()
			stats.PatternMatches += ruleCount
			stats.TotalMatches += ruleCount
			stats.MatchesByRule[rule.Name] += ruleCount
		}
	}

	if len(stats.MatchesByRule) == 0 {
		stats.MatchesByRule = nil
	}
	return BytesResult{Data: work, Stats: stats}, nil
}

// RedactString redacts a string for source before persistence.
func (p *Pipeline) RedactString(ctx context.Context, source SourceKind, input string) (StringResult, error) {
	res, err := p.RedactBytes(ctx, source, []byte(input))
	if err != nil {
		return StringResult{}, err
	}
	return StringResult{Text: string(res.Data), Stats: res.Stats}, nil
}

// RedactEventFields redacts every field value of a structured event map before
// persistence into the SQLite events table, aggregating audit stats.
func (p *Pipeline) RedactEventFields(
	ctx context.Context, fields map[string]string,
) (map[string]string, AuditStats, error) {
	total := AuditStats{
		Source:        SourceEvent,
		MatchesByRule: make(map[string]int),
	}
	out := make(map[string]string, len(fields))
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		res, err := p.RedactString(ctx, SourceEvent, fields[k])
		if err != nil {
			return nil, AuditStats{}, err
		}
		out[k] = res.Text
		mergeAuditStats(&total, res.Stats)
	}
	if len(total.MatchesByRule) == 0 {
		total.MatchesByRule = nil
	}
	return out, total, nil
}

func replaceLiteralRuneSafe(data, needle, replacement []byte) ([]byte, int, int64) {
	if len(needle) == 0 || !bytes.Contains(data, needle) {
		return data, 0, 0
	}
	var out bytes.Buffer
	out.Grow(len(data))
	count := 0
	var removed int64
	pos := 0
	for pos < len(data) {
		idx := bytes.Index(data[pos:], needle)
		if idx < 0 {
			out.Write(data[pos:])
			break
		}
		matchStart := pos + idx
		matchEnd := matchStart + len(needle)
		if !isRuneBoundary(data, matchStart) || !isRuneBoundary(data, matchEnd) {
			out.Write(data[pos : matchStart+1])
			pos = matchStart + 1
			continue
		}
		out.Write(data[pos:matchStart])
		out.Write(replacement)
		count++
		removed += int64(len(needle))
		pos = matchEnd
	}
	return out.Bytes(), count, removed
}

func isRuneBoundary(b []byte, idx int) bool {
	if idx == 0 || idx == len(b) {
		return true
	}
	if idx < 0 || idx > len(b) {
		return false
	}
	return utf8.RuneStart(b[idx])
}

func isAlreadyRedactedMatch(work []byte, loc []int, secretGroup int, placeholder []byte) bool {
	groupIdx := secretGroup * 2
	if secretGroup <= 0 || groupIdx+1 >= len(loc) {
		groupIdx = 0
	}
	start, end := loc[groupIdx], loc[groupIdx+1]
	if start < 0 || end < start || end > len(work) {
		return false
	}
	val := work[start:end]
	return bytes.Equal(val, placeholder) || isRedactedToken(val)
}

var builtinRedactedTokens = map[string]struct{}{
	DefaultPlaceholder:          {},
	"[REDACTED:PRIVATE_KEY]":    {},
	"[REDACTED:AUTH_HEADER]":    {},
	"[REDACTED:COOKIE]":         {},
	"[REDACTED:GITHUB_TOKEN]":   {},
	"[REDACTED:GITLAB_TOKEN]":   {},
	"[REDACTED:HF_TOKEN]":       {},
	"[REDACTED:API_KEY]":        {},
	"[REDACTED:AWS_KEY]":        {},
	"[REDACTED:GOOGLE_API_KEY]": {},
	"[REDACTED:SLACK_TOKEN]":    {},
	"[REDACTED:JWT]":            {},
	"[REDACTED:URL_CRED]":       {},
	"[REDACTED:SECRET]":         {},
}

func isRedactedToken(b []byte) bool {
	_, ok := builtinRedactedTokens[string(b)]
	return ok
}
