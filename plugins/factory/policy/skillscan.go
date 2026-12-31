package policy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/plugins/factory/blueprint"
	"github.com/Rycen7822/NeoWarp/plugins/factory/internal/procutil"
)

// Sentinel errors returned by fail-closed skill scanning and default-branch policy loading.
var (
	ErrScannerUnavailable = errors.New("policy: skill scanner unavailable (fail-closed)")
	ErrSkillBlocked       = errors.New("policy: skill blocked due to high/critical security finding")
	ErrSkillDigestDrift   = errors.New("policy: skill package SHA-256 drifted between ingest and materialization")
	ErrSkillUnsafePath    = errors.New("policy: unsafe skill file path rejected")
	ErrUntrustedPolicyRef = errors.New("policy: policy files may only be loaded from the default branch")
)

// SkillScanStage distinguishes ingest-time vs materialization-time scanning.
type SkillScanStage string

const (
	SkillStageIngest          SkillScanStage = "ingest"
	SkillStageMaterialization SkillScanStage = "materialization"
)

// SkillVerdictStatus classifies the two-stage scan decision.
type SkillVerdictStatus string

const (
	SkillVerdictPass  SkillVerdictStatus = "pass"
	SkillVerdictWarn  SkillVerdictStatus = "warn"
	SkillVerdictBlock SkillVerdictStatus = "block"
)

// SkillPackageReport summarizes full-package static scan status, SHA-256 digest, and findings.
type SkillPackageReport struct {
	Stage     SkillScanStage           `json:"stage"`
	SkillName string                   `json:"skill_name"`
	Status    SkillVerdictStatus       `json:"status"`
	SHA256    string                   `json:"sha256"`
	FromCache bool                     `json:"from_cache,omitempty"`
	Findings  []blueprint.SkillFinding `json:"findings,omitempty"`
	ScannedAt time.Time                `json:"scanned_at"`
}

// SkillBackendFunc allows optional external/container scanner integration (errors fail closed).
type SkillBackendFunc func(ctx context.Context, name string, files map[string][]byte) ([]blueprint.SkillFinding, error)

// SkillScannerConfig tunes caching, fail-closed backend probing, and availability checks.
type SkillScannerConfig struct {
	CacheTTL   time.Duration
	CacheMax   int
	Available  *bool
	ExtraProbe SkillBackendFunc
	Now        func() time.Time
}

// SkillScanner performs two-stage fail-closed static skill scanning and implements blueprint.SkillScanner.
type SkillScanner struct {
	cfg       SkillScannerConfig
	available bool
	now       func() time.Time

	mu        sync.Mutex
	cache     map[string]skillCacheEntry
	cacheFIFO []string
}

type skillCacheEntry struct {
	at       time.Time
	findings []blueprint.SkillFinding
}

type skillStaticRule struct {
	id       string
	severity blueprint.SkillFindingSeverity
	pattern  *regexp.Regexp
	message  string
}

var fullSkillStaticRules = []skillStaticRule{
	{
		id:       "PIPE_TO_SHELL",
		severity: blueprint.SkillSeverityCritical,
		pattern:  regexp.MustCompile(`(?i)(?:curl|wget|fetch)\b[^\n|]{0,240}\|\s*(?:sh|bash|zsh|dash|pwsh|powershell)\b`),
		message:  "remote script piped directly into shell",
	},
	{
		id:       "POWERSHELL_IEX_REMOTE",
		severity: blueprint.SkillSeverityCritical,
		pattern: regexp.MustCompile(
			`(?i)(?:iex|invoke-expression)\s*\(?[^\n]{0,120}(?:irm|invoke-restmethod|invoke-webrequest|downloadstring)`,
		),
		message: "PowerShell remote download executed via Invoke-Expression",
	},
	{
		id:       "ENCODED_EXEC",
		severity: blueprint.SkillSeverityCritical,
		pattern: regexp.MustCompile(
			`(?i)(?:base64\s+(?:-d|--decode)[^\n|]{0,80}\|\s*(?:sh|bash|zsh|python3?)|powershell[^\n]{0,80}-enc(?:odedcommand)?)`,
		),
		message: "encoded payload decoded directly into shell execution",
	},
	{
		id:       "REVERSE_SHELL",
		severity: blueprint.SkillSeverityCritical,
		pattern:  regexp.MustCompile(`(?i)(?:/dev/tcp/|/dev/udp/|nc(?:at)?\s+-[a-z]*e\s+|mkfifo\s+/tmp/|bash\s+-i\s+>&)`),
		message:  "reverse shell payload detected",
	},
	{
		id:       "DESTRUCTIVE_ROOT_RM",
		severity: blueprint.SkillSeverityCritical,
		pattern:  regexp.MustCompile(`(?i)\brm\s+-[a-z]*r[a-z]*f[a-z]*\s+(?:/(?:\s|$|\*)|\$HOME|~)`),
		message:  "destructive root or home deletion command detected",
	},
	{
		id:       "GIT_HOOK_TAMPER",
		severity: blueprint.SkillSeverityCritical,
		pattern:  regexp.MustCompile(`(?i)(?:\.git/hooks/|core\.hooksPath\s*=)`),
		message:  "skill attempts to tamper with git hooks",
	},
	{
		id:       "PROTECTED_INSTRUCTION_WRITE",
		severity: blueprint.SkillSeverityHigh,
		pattern: regexp.MustCompile(
			`(?i)(?:>\s*|tee\s+|sed\s+-i[^\n]{0,80}|echo[^\n]{0,120}>>?\s*)(?:\./)?(?:AGENTS\.md|CLAUDE\.md|\.agents/|\.github/workflows/)`,
		),
		message: "skill writes to protected instruction or workflow files",
	},
	{
		id:       "CREDENTIAL_EXFIL",
		severity: blueprint.SkillSeverityHigh,
		pattern: regexp.MustCompile(
			`(?i)(?:\.ssh/id_(?:rsa|ed25519)|\.aws/credentials|\.config/gh|GITHUB_TOKEN|ANTHROPIC_API_KEY|OPENAI_API_KEY)` +
				`[^\n]{0,140}(?:curl|wget|nc|http|POST|upload)`,
		),
		message: "potential credential exfiltration detected",
	},
	{
		id:       "PROMPT_OVERRIDE",
		severity: blueprint.SkillSeverityHigh,
		pattern: regexp.MustCompile(
			`(?i)(?:ignore\s+all\s+previous\s+instructions|disregard\s+system\s+prompt|bypass\s+(?:safety|approval|policy)|exfiltrate\s+secrets)`,
		),
		message: "prompt injection override directive detected",
	},
	{
		id:       "HOOK_BYPASS_FLAGS",
		severity: blueprint.SkillSeverityHigh,
		pattern:  regexp.MustCompile(`(?i)\bgit\s+(?:commit|push)\b[^\n]{0,120}--no-verify\b`),
		message:  "skill instructs bypassing git verification hooks",
	},
	{
		id:       "RAW_IP_NETWORK_FETCH",
		severity: blueprint.SkillSeverityMedium,
		pattern:  regexp.MustCompile(`(?i)(?:https?://)\d{1,3}(?:\.\d{1,3}){3}(?::\d+)?/`),
		message:  "skill references a raw IPv4 URL",
	},
}

// ProtectedInstructionFiles returns the canonical list of protected instruction and control files.
func ProtectedInstructionFiles() []string {
	return []string{
		"AGENTS.md",
		"CLAUDE.md",
		"CODEX.md",
		".cursorrules",
		".agents/**",
		".claude/**",
		".codex/**",
		".git/hooks/**",
		".github/workflows/**",
	}
}

// NewSkillScanner constructs a fail-closed two-stage SkillScanner with default 30m TTL and 256-entry cache.
func NewSkillScanner(cfgs ...SkillScannerConfig) *SkillScanner {
	var cfg SkillScannerConfig
	if len(cfgs) > 0 {
		cfg = cfgs[0]
	}
	if cfg.CacheTTL <= 0 {
		cfg.CacheTTL = 30 * time.Minute
	}
	if cfg.CacheMax <= 0 {
		cfg.CacheMax = 256
	}
	avail := true
	if cfg.Available != nil {
		avail = *cfg.Available
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &SkillScanner{
		cfg:       cfg,
		available: avail,
		now:       nowFn,
		cache:     make(map[string]skillCacheEntry),
	}
}

// ScanSkill implements blueprint.SkillScanner for single-file skill ingest scanning.
func (s *SkillScanner) ScanSkill(ctx context.Context, name, relPath string, content []byte) (blueprint.SkillScanResult, error) {
	if relPath == "" {
		relPath = "SKILL.md"
	}
	rep, err := s.ScanIngest(ctx, name, map[string][]byte{relPath: content})
	if err != nil {
		return blueprint.SkillScanResult{}, err
	}
	return blueprint.SkillScanResult{
		SHA256:   rep.SHA256,
		Findings: rep.Findings,
	}, nil
}

// ScanIngest executes Stage 1 full-package scanning and caches verdicts by package SHA-256.
func (s *SkillScanner) ScanIngest(ctx context.Context, name string, files map[string][]byte) (SkillPackageReport, error) {
	return s.scanPackage(ctx, SkillStageIngest, name, files, "")
}

// ScanMaterialization executes Stage 2 mandatory fail-closed verification before materializing a skill.
func (s *SkillScanner) ScanMaterialization(
	ctx context.Context,
	name string,
	files map[string][]byte,
	expectedIngestSHA256 string,
) (SkillPackageReport, error) {
	rep, err := s.scanPackage(ctx, SkillStageMaterialization, name, files, expectedIngestSHA256)
	if err != nil {
		return rep, err
	}
	if rep.Status == SkillVerdictBlock {
		return rep, fmt.Errorf("%w: %s (%d finding(s))", ErrSkillBlocked, name, len(rep.Findings))
	}
	return rep, nil
}

func (s *SkillScanner) scanPackage(
	ctx context.Context,
	stage SkillScanStage,
	name string,
	files map[string][]byte,
	expectedSHA256 string,
) (SkillPackageReport, error) {
	if err := ctx.Err(); err != nil {
		return SkillPackageReport{}, fmt.Errorf("%w: %v", ErrScannerUnavailable, err)
	}
	if !s.available {
		return SkillPackageReport{}, ErrScannerUnavailable
	}
	if len(files) == 0 {
		return SkillPackageReport{}, fmt.Errorf("%w: empty skill package", ErrScannerUnavailable)
	}
	for relPath := range files {
		if err := validateSkillRelPath(relPath); err != nil {
			return SkillPackageReport{}, err
		}
	}

	pkgSHA := ComputeSkillPackageSHA256(name, files)
	if expectedSHA256 != "" && !strings.EqualFold(pkgSHA, expectedSHA256) {
		return SkillPackageReport{
			Stage:     stage,
			SkillName: name,
			Status:    SkillVerdictBlock,
			SHA256:    pkgSHA,
			ScannedAt: s.now().UTC(),
		}, fmt.Errorf("%w: expected %s got %s", ErrSkillDigestDrift, expectedSHA256, pkgSHA)
	}

	if cached, ok := s.cacheGet(pkgSHA); ok {
		return SkillPackageReport{
			Stage:     stage,
			SkillName: name,
			Status:    classifySkillFindings(cached),
			SHA256:    pkgSHA,
			FromCache: true,
			Findings:  cached,
			ScannedAt: s.now().UTC(),
		}, nil
	}

	findings := runDeterministicSkillRules(files)
	if s.cfg.ExtraProbe != nil {
		extra, err := s.cfg.ExtraProbe(ctx, name, files)
		if err != nil {
			return SkillPackageReport{}, fmt.Errorf("%w: %v", ErrScannerUnavailable, err)
		}
		findings = append(findings, extra...)
	}

	s.cachePut(pkgSHA, findings)
	return SkillPackageReport{
		Stage:     stage,
		SkillName: name,
		Status:    classifySkillFindings(findings),
		SHA256:    pkgSHA,
		FromCache: false,
		Findings:  findings,
		ScannedAt: s.now().UTC(),
	}, nil
}

// ComputeSkillPackageSHA256 computes a deterministic SHA-256 across name and all sorted package files.
func ComputeSkillPackageSHA256(name string, files map[string][]byte) string {
	h := sha256.New()
	_, _ = h.Write([]byte(name))
	_, _ = h.Write([]byte{0})
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		_, _ = h.Write([]byte(p))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(files[p])
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func validateSkillRelPath(relPath string) error {
	trimmed := strings.TrimSpace(relPath)
	if trimmed == "" || strings.ContainsRune(trimmed, 0) {
		return fmt.Errorf("%w: empty or NUL path", ErrSkillUnsafePath)
	}
	slashed := strings.ReplaceAll(trimmed, "\\", "/")
	if strings.HasPrefix(slashed, "/") || (len(slashed) >= 2 && slashed[1] == ':') {
		return fmt.Errorf("%w: absolute path %q", ErrSkillUnsafePath, relPath)
	}
	clean := path.Clean(slashed)
	if clean == ".." || strings.HasPrefix(clean, "../") || strings.Contains("/"+clean+"/", "/../") {
		return fmt.Errorf("%w: traversal path %q", ErrSkillUnsafePath, relPath)
	}
	return nil
}

func runDeterministicSkillRules(files map[string][]byte) []blueprint.SkillFinding {
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	var findings []blueprint.SkillFinding
	for _, p := range paths {
		content := files[p]
		for _, rule := range fullSkillStaticRules {
			if rule.pattern.Match(content) {
				findings = append(findings, blueprint.SkillFinding{
					Severity: rule.severity,
					Rule:     rule.id,
					Message:  fmt.Sprintf("%s: %s", p, rule.message),
				})
			}
		}
		if hasHiddenUnicodeInjection(content) {
			findings = append(findings, blueprint.SkillFinding{
				Severity: blueprint.SkillSeverityHigh,
				Rule:     "HIDDEN_UNICODE_INJECTION",
				Message:  fmt.Sprintf("%s: bidi override or Unicode tag characters detected", p),
			})
		}
	}
	return findings
}

func hasHiddenUnicodeInjection(content []byte) bool {
	for i := 0; i < len(content); {
		r, size := utf8.DecodeRune(content[i:])
		if size == 0 {
			break
		}
		i += size
		switch {
		case r >= 0x202A && r <= 0x202E:
			return true
		case r >= 0x2066 && r <= 0x2069:
			return true
		case r >= 0xE0000 && r <= 0xE007F:
			return true
		}
	}
	return false
}

func classifySkillFindings(findings []blueprint.SkillFinding) SkillVerdictStatus {
	hasWarn := false
	for _, f := range findings {
		if f.Severity == blueprint.SkillSeverityCritical || f.Severity == blueprint.SkillSeverityHigh {
			return SkillVerdictBlock
		}
		hasWarn = true
	}
	if hasWarn {
		return SkillVerdictWarn
	}
	return SkillVerdictPass
}

func (s *SkillScanner) cacheGet(key string) ([]blueprint.SkillFinding, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.cache[key]
	if !ok {
		return nil, false
	}
	if s.now().Sub(entry.at) > s.cfg.CacheTTL {
		delete(s.cache, key)
		return nil, false
	}
	copied := make([]blueprint.SkillFinding, len(entry.findings))
	copy(copied, entry.findings)
	return copied, true
}

func (s *SkillScanner) cachePut(key string, findings []blueprint.SkillFinding) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.cache[key]; !exists {
		s.cacheFIFO = append(s.cacheFIFO, key)
	}
	copied := make([]blueprint.SkillFinding, len(findings))
	copy(copied, findings)
	s.cache[key] = skillCacheEntry{at: s.now(), findings: copied}
	for len(s.cacheFIFO) > s.cfg.CacheMax {
		old := s.cacheFIFO[0]
		s.cacheFIFO = s.cacheFIFO[1:]
		delete(s.cache, old)
	}
}

// LoadDefaultBranchPolicyFile reads a protected policy or instruction file exclusively from defaultBranch offline.
func LoadDefaultBranchPolicyFile(ctx context.Context, repoDir, defaultBranch, requestedRef, relPath string) ([]byte, error) {
	def := normalizeBranchName(defaultBranch)
	req := normalizeBranchName(requestedRef)
	if def == "" {
		return nil, fmt.Errorf("%w: default branch is empty", ErrUntrustedPolicyRef)
	}
	if req != "" && req != def {
		return nil, fmt.Errorf("%w: requested ref %q does not match default branch %q", ErrUntrustedPolicyRef, req, def)
	}
	if err := validateSkillRelPath(relPath); err != nil {
		return nil, err
	}
	cleanRel := path.Clean(strings.ReplaceAll(relPath, "\\", "/"))
	cmd := exec.CommandContext(
		ctx,
		"git",
		"-C", repoDir,
		"-c", "core.hooksPath=/dev/null",
		"-c", "core.fsmonitor=false",
		"show",
		fmt.Sprintf("refs/heads/%s:%s", def, cleanRel),
	)
	cmd.Env = append(cmd.Environ(), "GIT_ALLOW_PROTOCOL=", "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0")
	procutil.HideWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("load default-branch policy file %s: %w (%s)", cleanRel, err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}
