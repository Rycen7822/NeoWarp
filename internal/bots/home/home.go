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
	"runtime"
	"strings"
	"sync"
	"unicode"

	"github.com/Rycen7822/NeoWarp/internal/pathguard"
	"github.com/Rycen7822/NeoWarp/internal/store/redact"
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
	reCamelSplitHome      = regexp.MustCompile(`([a-z0-9])([A-Z])`)
	toolsSecretQueryWords = map[string]bool{
		"key": true, "apikey": true, "token": true, "secret": true,
		"password": true, "passwd": true, "pwd": true, "sig": true,
		"signature": true, "auth": true, "credential": true, "credentials": true,
	}
	toolsSecretRedactor, _ = redact.NewPipeline(redact.Config{})

	homeLocksMu sync.Mutex
	homeLocks   = make(map[string]*sync.Mutex)

	// ErrInvalidSlug indicates a bot slug violates ^[a-z0-9]+(?:-[a-z0-9]+)*$.
	ErrInvalidSlug = errors.New("bots/home: invalid bot slug")
	// ErrHomeAlreadyExists indicates the bot home folder already exists.
	ErrHomeAlreadyExists = errors.New("bots/home: bot home already exists")
	// ErrHomeNotOwned indicates bot.json in the target folder belongs to a different bot ID.
	ErrHomeNotOwned = errors.New("bots/home: bot folder is owned by another bot")
	// ErrPlaintextSecret indicates tools.json contains a forbidden plaintext secret.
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
	if !reValidSlug.MatchString(slug) || isWindowsReservedName(slug) {
		return fmt.Errorf("%w: %q", ErrInvalidSlug, slug)
	}
	return nil
}

func isWindowsReservedName(name string) bool {
	base := name
	if dot := strings.IndexByte(base, '.'); dot >= 0 {
		base = base[:dot]
	}
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	default:
		return false
	}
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
		{name: "bot.json", body: string(botJSONBytes)},
	}
	for _, f := range managed {
		target := filepath.Join(folder, f.name)
		cur, readErr := os.ReadFile(target)
		if readErr == nil && string(cur) == f.body {
			continue
		}
		if err := writeAtomicText(target, f.body); err != nil {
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
			hasFlagSecretAssignment(val) || hasToolsURLSecret(val) || matchesToolsRedactor(val) {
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

func hasToolsURLSecret(val string) bool {
	if !strings.Contains(val, "://") {
		return false
	}
	tokens := strings.FieldsFunc(val, func(r rune) bool {
		return unicode.IsSpace(r) || r == '"' || r == '\'' || r == '`' || r == '<' || r == '>'
	})
	for _, tok := range tokens {
		schemeIdx := strings.Index(tok, "://")
		if schemeIdx <= 0 {
			continue
		}
		if eqIdx := strings.LastIndexByte(tok[:schemeIdx], '='); eqIdx >= 0 {
			tok = tok[eqIdx+1:]
			schemeIdx = strings.Index(tok, "://")
			if schemeIdx <= 0 {
				continue
			}
		}
		scheme := strings.ToLower(tok[:schemeIdx])
		rest := tok[schemeIdx+3:]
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
		if u, err := url.Parse(tok); err == nil && u.User != nil {
			_, hasPass := u.User.Password()
			if hasPass || (u.User.Username() != "" && (scheme == "http" || scheme == "https")) {
				return true
			}
		}
		if qIdx := strings.IndexByte(rest, '?'); qIdx >= 0 {
			rawQuery := rest[qIdx+1:]
			if hash := strings.IndexByte(rawQuery, '#'); hash >= 0 {
				rawQuery = rawQuery[:hash]
			}
			if toolsQueryHasSecret(rawQuery) {
				return true
			}
		}
	}
	return false
}

func toolsQueryHasSecret(rawQuery string) bool {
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
		if isToolsSecretQueryKey(k) || (k != rawKey && isToolsSecretQueryKey(rawKey)) {
			return true
		}
	}
	return false
}

func isToolsSecretQueryKey(name string) bool {
	expanded := reCamelSplitHome.ReplaceAllString(name, "$1 $2")
	for _, part := range strings.FieldsFunc(strings.ToLower(expanded), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if toolsSecretQueryWords[part] {
			return true
		}
	}
	return false
}

func matchesToolsRedactor(val string) bool {
	if toolsSecretRedactor == nil || val == "" {
		return false
	}
	res, err := toolsSecretRedactor.RedactString(context.Background(), redact.SourceEvent, val)
	return err == nil && res.Stats.TotalMatches > 0
}

func lockHomePath(folder string) func() {
	clean := filepath.Clean(folder)
	if abs, err := filepath.Abs(clean); err == nil {
		clean = abs
	}
	if realPath, err := filepath.EvalSymlinks(clean); err == nil {
		clean = realPath
	}
	if runtime.GOOS == "windows" {
		clean = strings.ToLower(clean)
	}
	homeLocksMu.Lock()
	l, ok := homeLocks[clean]
	if !ok {
		l = &sync.Mutex{}
		homeLocks[clean] = l
	}
	homeLocksMu.Unlock()
	l.Lock()
	return l.Unlock
}

// StarterSoul returns the default SOUL.md scaffold for a new bot.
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
		if line == "" {
			if len(para) > 0 {
				break
			}
			continue
		}
		if strings.HasPrefix(line, "#") {
			if len(para) > 0 {
				break
			}
			continue
		}
		para = append(para, line)
	}
	return strings.Join(para, " ")
}

// Templates returns NeoWarp's built-in starter bot templates.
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

// FindTemplate locates a built-in template by ID.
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
		"",
		"NeoWarp writes this file, CLAUDE.md, and bot.json; direct edits are replaced.",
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

func writeAtomicText(path, text string) error {
	return pathguard.WriteFileAtomic(path, []byte(text), 0o600)
}
