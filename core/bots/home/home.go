// Package home manages a NeoWarp bot's local home directory (SOUL.md, MEMORY.md,
// memory/, skills/, managed AGENTS.md/CLAUDE.md/bot.json), preamble construction,
// incremental turn context sync, turn-end memory reconciliation, conflict-aware
// undo, monthly journals, and cross-CLI skill syncing.
package home

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"github.com/Rycen7822/NeoWarp/platform/pathguard"
	"github.com/Rycen7822/NeoWarp/platform/redact"
)

const (
	// MemorySeedIntro is the instructional header in a freshly seeded MEMORY.md.
	MemorySeedIntro = "One line per fact, newest first. Longer notes go in memory/<topic>.md."
	// MemorySeed is the initial content of a new bot's MEMORY.md.
	MemorySeed = "# Memory\n\n" + MemorySeedIntro + "\n"
)

var (
	reValidSlug = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
	reSecretVal = regexp.MustCompile(
		`(?i)(?:(?:^|[\s"'=,])plain:\S|\bbearer\s+\S|\bsk-[a-z0-9_-]{12,}|\bgh[pousr]_[a-z0-9]{16,}|` +
			`\bxox[baprs]-[a-z0-9-]{10,}|-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----)`,
	)
	reSecretKey = regexp.MustCompile(
		`(?i)(?:api[_-]?key|private[_-]?key|auth[_-]?token|access[_-]?token|refresh[_-]?token|` +
			`client[_-]?secret|x[_-]?token|token|password|passwd|secret|cookie|authorization)`,
	)
	reCamelSplitHome    = regexp.MustCompile(`([a-z0-9])([A-Z])`)
	urlSecretQueryWords = map[string]bool{
		"key": true, "apikey": true, "token": true, "secret": true,
		"password": true, "passwd": true, "pwd": true, "sig": true,
		"signature": true, "auth": true, "credential": true, "credentials": true,
	}
	defaultSecretRedactor, _ = redact.NewPipeline(redact.Config{})

	// ErrInvalidSlug indicates a bot slug violates ^[a-z0-9]+(?:-[a-z0-9]+)*$.
	ErrInvalidSlug       = errors.New("bots/home: invalid bot slug")
	ErrHomeAlreadyExists = errors.New("bots/home: bot home already exists")
	// ErrHomeNotOwned indicates bot.json in the target folder belongs to a different bot ID.
	ErrHomeNotOwned    = errors.New("bots/home: bot folder is owned by another bot")
	ErrPlaintextSecret = errors.New("bots/home: plaintext secret forbidden in tools.json")
)

// BotConfig captures the managed metadata written to bot.json and AGENTS.md.
type BotConfig struct {
	ID                   string            `json:"id"`
	Slug                 string            `json:"slug"`
	Name                 string            `json:"name"`
	Agent                string            `json:"agent"`
	AllowWorkerApprovals bool              `json:"allow_worker_approvals,omitempty"`
	CLIHomeOverrides     map[string]string `json:"cli_home_overrides,omitempty"`
	TemplateID           string            `json:"template_id,omitempty"`
}

// Template describes a built-in starter Bot personality template.
type Template struct {
	ID          string
	Name        string
	Summary     string
	DefaultSlug string
	Soul        string
}

// ValidateSlug checks slug against ^[a-z0-9]+(?:-[a-z0-9]+)*$ and rejects
// Windows reserved device names (CON, PRN, AUX, NUL, COM1..9, LPT1..9).
func ValidateSlug(slug string) error {
	if !reValidSlug.MatchString(slug) || pathguard.IsWindowsReservedName(slug) {
		return fmt.Errorf("%w: %q", ErrInvalidSlug, slug)
	}
	return nil
}

// DeriveSlug converts a display name into a valid lowercase kebab-case slug,
// falling back to a generated identifier prefixed with fallbackPrefix.
func DeriveSlug(name, fallbackPrefix string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if b.Len() > 0 && !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
	}
	slug := strings.Trim(b.String(), "-")
	if ValidateSlug(slug) != nil {
		if strings.TrimSpace(fallbackPrefix) == "" {
			fallbackPrefix = "bot"
		}
		return newShortID(fallbackPrefix)
	}
	return slug
}

// ReserveHome exclusively creates <botsRoot>/<slug> so concurrent creators
// never share the same bot home directory.
func ReserveHome(botsRoot, slug string) (string, error) {
	if err := ValidateSlug(slug); err != nil {
		return "", err
	}
	if strings.TrimSpace(botsRoot) == "" {
		return "", errors.New("bots/home: bots root is required")
	}
	if err := os.MkdirAll(botsRoot, 0o700); err != nil {
		return "", err
	}
	folder := filepath.Join(filepath.Clean(botsRoot), slug)
	if err := os.Mkdir(folder, 0o700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("%w: %s", ErrHomeAlreadyExists, folder)
		}
		return "", err
	}
	return folder, nil
}

// AssertBotOwnsHome refuses operations against a folder whose bot.json names a
// different bot ID. A missing bot.json (fresh or partially removed home) is allowed.
func AssertBotOwnsHome(folder, botID string) error {
	raw, err := os.ReadFile(filepath.Join(folder, "bot.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var doc struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("bots/home: parse bot.json: %w", err)
	}
	if doc.ID != "" && doc.ID != botID {
		return fmt.Errorf("%w: folder=%s owner=%s want=%s", ErrHomeNotOwned, folder, doc.ID, botID)
	}
	return nil
}

// WriteHome idempotently initializes or refreshes a bot home directory. User-owned
// SOUL.md and MEMORY.md are created exclusively (never overwritten); NeoWarp-managed
// AGENTS.md, CLAUDE.md, and bot.json are rewritten only when changed.
func WriteHome(folder string, cfg BotConfig, soul string) error {
	if err := AssertBotOwnsHome(folder, cfg.ID); err != nil {
		return err
	}
	for _, sub := range []string{"memory", "skills"} {
		if err := os.MkdirAll(filepath.Join(folder, sub), 0o700); err != nil {
			return err
		}
	}
	if strings.TrimSpace(soul) == "" {
		soul = StarterSoul(cfg.Name)
	}
	if err := writeExclusiveIfMissing(filepath.Join(folder, "SOUL.md"), soul); err != nil {
		return err
	}
	if err := writeExclusiveIfMissing(filepath.Join(folder, "MEMORY.md"), MemorySeed); err != nil {
		return err
	}

	botJSONBytes, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	botJSONBytes = append(botJSONBytes, '\n')

	managed := []struct {
		name string
		body string
	}{
		{name: "AGENTS.md", body: renderManagedAgentsMD(cfg.Name)},
		{name: "CLAUDE.md", body: "@AGENTS.md\n"},
		{name: OpenUIReferenceFileName, body: OpenUIReferenceDoc()},
		{name: "bot.json", body: string(botJSONBytes)},
	}
	for _, f := range managed {
		target := filepath.Join(folder, f.name)
		cur, readErr := os.ReadFile(target)
		if readErr == nil && string(cur) == f.body {
			continue
		}
		if err := pathguard.WriteFileAtomic(target, []byte(f.body), 0o600); err != nil {
			return err
		}
	}
	return nil
}

// ValidateToolsJSONNoSecrets inspects a bot's tools.json payload and rejects any
// plaintext secret values; credentials must live in the OS sealed credential store.
func ValidateToolsJSONNoSecrets(raw []byte) error {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("bots/home: parse tools.json: %w", err)
	}
	return walkNoSecrets("", doc)
}

func walkNoSecrets(key string, v any) error {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if err := walkNoSecrets(k, val); err != nil {
				return err
			}
		}
	case []any:
		for _, item := range x {
			if err := walkNoSecrets(key, item); err != nil {
				return err
			}
		}
	case string:
		val := strings.TrimSpace(x)
		if val == "" || strings.HasPrefix(val, "sealed:") || strings.HasPrefix(val, "cred:") {
			return nil
		}
		if reSecretKey.MatchString(key) || reSecretVal.MatchString(val) ||
			hasFlagSecretAssignment(val) || TextContainsURLSecret(val) || MatchesSecretRedactor(val) {
			return fmt.Errorf("%w: field %q", ErrPlaintextSecret, key)
		}
	}
	return nil
}

func hasFlagSecretAssignment(val string) bool {
	if !strings.HasPrefix(val, "-") {
		return false
	}
	flagName, flagVal, ok := strings.Cut(val, "=")
	if !ok {
		return false
	}
	flagVal = strings.TrimSpace(flagVal)
	if flagVal == "" || strings.HasPrefix(flagVal, "sealed:") || strings.HasPrefix(flagVal, "cred:") {
		return false
	}
	return reSecretKey.MatchString(strings.TrimLeft(flagName, "-"))
}

// TextContainsURLSecret reports whether val contains a URL carrying embedded
// userinfo credentials or a secret-like query parameter value.
func TextContainsURLSecret(val string) bool {
	if !strings.Contains(val, "://") {
		return false
	}
	tokens := strings.FieldsFunc(val, func(r rune) bool {
		return unicode.IsSpace(r) || r == '"' || r == '\'' || r == '`' || r == '<' || r == '>'
	})
	for _, tok := range tokens {
		for rem := tok; ; {
			schemeIdx := strings.Index(rem, "://")
			if schemeIdx <= 0 {
				break
			}
			start := schemeIdx
			for start > 0 && isURLSchemeChar(rem[start-1]) {
				start--
			}
			rest := rem[schemeIdx+3:]
			if start < schemeIdx && isASCIILetterByte(rem[start]) && urlRestHasSecret(strings.ToLower(rem[start:schemeIdx]), rest) {
				return true
			}
			rem = rest
		}
	}
	return false
}

func urlRestHasSecret(scheme, rest string) bool {
	authEnd := strings.IndexAny(rest, "/?#")
	authority := rest
	if authEnd >= 0 {
		authority = rest[:authEnd]
	}
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		userinfo := authority[:at]
		if userinfo != "" && userinfo != ":" &&
			(strings.Contains(userinfo, ":") || scheme == "http" || scheme == "https") {
			return true
		}
	}
	if qIdx := strings.IndexByte(rest, '?'); qIdx >= 0 {
		rawQuery := rest[qIdx+1:]
		if hash := strings.IndexByte(rawQuery, '#'); hash >= 0 {
			rawQuery = rawQuery[:hash]
		}
		if urlQueryHasSecret(rawQuery) {
			return true
		}
	}
	return false
}

func isASCIILetterByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isURLSchemeChar(b byte) bool {
	return isASCIILetterByte(b) || (b >= '0' && b <= '9') || b == '+' || b == '-' || b == '.'
}

func urlQueryHasSecret(rawQuery string) bool {
	trimmed := strings.TrimRight(rawQuery, ";.,)]}")
	for _, part := range strings.FieldsFunc(trimmed, func(r rune) bool {
		return r == '&' || r == ';'
	}) {
		if part == "" {
			continue
		}
		k, v, hasEq := strings.Cut(part, "=")
		if !hasEq {
			continue
		}
		if unescV, err := url.QueryUnescape(v); err == nil {
			v = unescV
		}
		if strings.TrimSpace(v) == "" {
			continue
		}
		rawKey := k
		if unescK, err := url.QueryUnescape(k); err == nil {
			k = unescK
		}
		if isSecretURLQueryKey(k) || (k != rawKey && isSecretURLQueryKey(rawKey)) {
			return true
		}
	}
	return false
}

func isSecretURLQueryKey(name string) bool {
	expanded := reCamelSplitHome.ReplaceAllString(name, "$1 $2")
	for _, part := range strings.FieldsFunc(strings.ToLower(expanded), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if urlSecretQueryWords[part] {
			return true
		}
	}
	return false
}

// MatchesSecretRedactor reports whether NeoWarp's default secret redaction
// pipeline detects any secret pattern in val.
func MatchesSecretRedactor(val string) bool {
	if defaultSecretRedactor == nil || strings.TrimSpace(val) == "" {
		return false
	}
	res, err := defaultSecretRedactor.RedactString(context.Background(), redact.SourceEvent, val)
	return err == nil && res.Stats.TotalMatches > 0
}

func StarterSoul(name string) string {
	return fmt.Sprintf(
		"# %s\n\nDescribe what %s helps your owner with here.\n\n## How I work\n\n- Keep updates concise and evidence-backed.\n",
		name, name,
	)
}

// ExtractSoulSummary extracts the first non-heading paragraph from SOUL.md.
func ExtractSoulSummary(soul string) string {
	var para []string
	for _, raw := range strings.Split(strings.ReplaceAll(soul, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			if len(para) > 0 {
				break
			}
			continue
		}
		para = append(para, line)
	}
	return strings.Join(para, " ")
}

func Templates() []Template {
	return []Template{
		{
			ID:          "general",
			Name:        "Assistant",
			Summary:     "General-purpose local engineering assistant for daily tasks and notes.",
			DefaultSlug: "assistant",
			Soul: "# Assistant\n\n" +
				"You help your owner track projects, investigate questions, and delegate code changes to workers.\n\n" +
				"## How I work\n\n- Lead with outcomes and concrete next steps.\n",
		},
		{
			ID:          "code-reviewer",
			Name:        "Code Reviewer",
			Summary:     "Reviews diffs, tracks pull requests, and verifies architecture and test discipline.",
			DefaultSlug: "code-reviewer",
			Soul: "# Code Reviewer\n\n" +
				"You review pull requests and local diffs for correctness, regressions, and architectural fit.\n\n" +
				"## How I work\n\n- Cite exact file paths, line numbers, and reproducible checks.\n",
		},
		{
			ID:          "research-assistant",
			Name:        "Research Assistant",
			Summary:     "Synthesizes codebases, experiment metrics, and technical literature.",
			DefaultSlug: "research-assistant",
			Soul: "# Research Assistant\n\n" +
				"You investigate technical questions, track experiments, and separate observations from interpretations.\n\n" +
				"## How I work\n\n- Ground every conclusion in primary source evidence.\n",
		},
		{
			ID:          "repo-maintainer",
			Name:        "Repo Maintainer",
			Summary:     "Keeps builds green, triages issues, and coordinates worktree workers.",
			DefaultSlug: "repo-maintainer",
			Soul: "# Repo Maintainer\n\n" +
				"You monitor repository health, CI regressions, and backlog work items.\n\n" +
				"## How I work\n\n- Delegate repository edits to isolated worktree workers and verify checks before reporting.\n",
		},
	}
}

func FindTemplate(id string) (Template, bool) {
	for _, tpl := range Templates() {
		if tpl.ID == id {
			return tpl, true
		}
	}
	return Template{}, false
}

func renderManagedAgentsMD(name string) string {
	return strings.Join([]string{
		"# " + name,
		"",
		fmt.Sprintf("You are %s, a bot that runs in NeoWarp. This folder is your home.", name),
		"",
		"- SOUL.md says who you are and how you work. Change it only when your owner asks.",
		"- MEMORY.md is your memory: one line per fact, details in memory/<topic>.md.",
		"- Keep it current: date new lines, never store secrets. Remove a line only with " +
			"`$NEOWARP_BOT_CLI bot memory forget --fact '...'`; lines removed any other way are restored.",
		"- You can render native interactive UI in replies and work-item notes using fenced ` ```openui ` blocks.",
		"",
		OpenUIGuide(),
		"",
		"NeoWarp writes this file, CLAUDE.md, OPENUI_REFERENCE.md, and bot.json; direct edits are replaced.",
		"",
	}, "\n")
}

func writeExclusiveIfMissing(path, text string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, writeErr := f.WriteString(text)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}
