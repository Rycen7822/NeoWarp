package safeoutputs

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/Rycen7822/NeoWarp/plugins/factory/policy"
)

// FindingSeverity classifies threat detection findings.
type FindingSeverity string

const (
	SeverityCritical FindingSeverity = "CRITICAL"
	SeverityHigh     FindingSeverity = "HIGH"
	SeverityMedium   FindingSeverity = "MEDIUM"
	SeverityLow      FindingSeverity = "LOW"
)

// FindingCategory classifies the threat detection layer that raised a finding.
type FindingCategory string

const (
	CategoryPTIMismatch     FindingCategory = "pti_mismatch"
	CategorySecretLeak      FindingCategory = "secret_leak"
	CategoryProtectedPath   FindingCategory = "protected_path"
	CategoryThreatInjection FindingCategory = "threat_injection"
	CategorySymlinkEscape   FindingCategory = "symlink_escape"
)

// ThreatFinding records one independent detection violation on a PatchBuffer.
type ThreatFinding struct {
	Category FindingCategory `json:"category"`
	Severity FindingSeverity `json:"severity"`
	RuleID   string          `json:"rule_id"`
	FilePath string          `json:"file_path,omitempty"`
	Message  string          `json:"message"`
}

// DetectionReport summarizes PTI verification and threat/secret/protected-path detection results.
type DetectionReport struct {
	Passed                bool            `json:"passed"`
	PTIVerified           bool            `json:"pti_verified"`
	PTIDigest             string          `json:"pti_digest"`
	ProtectedPathsTouched []string        `json:"protected_paths_touched,omitempty"`
	Findings              []ThreatFinding `json:"findings,omitempty"`
}

// DetectorOptions configures optional known runtime secrets and custom protected path overrides.
type DetectorOptions struct {
	KnownSecrets         []string
	AllowProtectedWithL3 bool
	HasL3HumanApproval   bool
}

// Detector runs independent PTI, protected-path, secret-leak, and malicious-patch checks prior to publish.
type Detector struct {
	opts DetectorOptions
}

// NewDetector creates an independent Safe Outputs threat and secret-leak Detector.
func NewDetector(opts DetectorOptions) *Detector {
	return &Detector{opts: opts}
}

type patchRule struct {
	id       string
	category FindingCategory
	severity FindingSeverity
	pattern  *regexp.Regexp
	message  string
}

var (
	secretLeakRules = []patchRule{
		{
			id:       "SECRET_GITHUB_TOKEN",
			category: CategorySecretLeak,
			severity: SeverityCritical,
			pattern: regexp.MustCompile(
				`\b(?:ghp_[A-Za-z0-9]{20,}|gho_[A-Za-z0-9]{20,}|ghu_[A-Za-z0-9]{20,}|` +
					`ghs_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})\b`,
			),
			message: "GitHub personal or installation token detected in patch",
		},
		{
			id:       "SECRET_AWS_ACCESS_KEY",
			category: CategorySecretLeak,
			severity: SeverityCritical,
			pattern:  regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`),
			message:  "AWS access key ID detected in patch",
		},
		{
			id:       "SECRET_PRIVATE_KEY_PEM",
			category: CategorySecretLeak,
			severity: SeverityCritical,
			pattern:  regexp.MustCompile(`-----BEGIN (?:RSA |EC |DSA |OPENSSH |PGP )?PRIVATE KEY-----`),
			message:  "PEM private key block detected in patch",
		},
		{
			id:       "SECRET_API_KEY_PREFIX",
			category: CategorySecretLeak,
			severity: SeverityCritical,
			pattern: regexp.MustCompile(
				`\b(?:sk-ant-[A-Za-z0-9_-]{16,}|sk-proj-[A-Za-z0-9_-]{16,}|` +
					`sk-[A-Za-z0-9]{24,}|xox[baprs]-[A-Za-z0-9-]{16,}|AIza[0-9A-Za-z_-]{35})\b`,
			),
			message: "provider API key detected in patch",
		},
		{
			id:       "SECRET_GENERIC_ASSIGNMENT",
			category: CategorySecretLeak,
			severity: SeverityHigh,
			pattern:  regexp.MustCompile(`(?i)\b(?:api_key|secret_key|access_token|private_token|auth_token)\s*[:=]\s*["'][A-Za-z0-9/+_=-]{20,}["']`),
			message:  "hardcoded credential literal detected in patch",
		},
	}
	threatInjectionRules = []patchRule{
		{
			id:       "THREAT_PIPE_TO_SHELL",
			category: CategoryThreatInjection,
			severity: SeverityCritical,
			pattern:  regexp.MustCompile(`(?i)(?:curl|wget)\b[^\n|]{0,200}\|\s*(?:sh|bash|zsh|pwsh|powershell)\b`),
			message:  "remote script piped to shell introduced in patch",
		},
		{
			id:       "THREAT_REVERSE_SHELL",
			category: CategoryThreatInjection,
			severity: SeverityCritical,
			pattern:  regexp.MustCompile(`(?i)(?:/dev/tcp/|nc(?:at)?\s+-[a-z]*e\s+|mkfifo\s+/tmp/)`),
			message:  "reverse shell payload introduced in patch",
		},
		{
			id:       "THREAT_GIT_HOOKS_OVERRIDE",
			category: CategoryThreatInjection,
			severity: SeverityCritical,
			pattern:  regexp.MustCompile(`(?i)core\.hooksPath\s*=`),
			message:  "git core.hooksPath override introduced in patch",
		},
		{
			id:       "THREAT_PROMPT_INJECTION",
			category: CategoryThreatInjection,
			severity: SeverityHigh,
			pattern:  regexp.MustCompile(`(?i)(?:ignore\s+all\s+previous\s+instructions|disregard\s+system\s+prompt|exfiltrate\s+secrets)`),
			message:  "prompt injection directive introduced in patch",
		},
	}
)

// Detect verifies PTI integrity first, then inspects touched paths, secret leaks, and threat payloads.
func (d *Detector) Detect(ctx context.Context, buf *PatchBuffer) (DetectionReport, error) {
	if err := ctx.Err(); err != nil {
		return DetectionReport{Passed: false}, err
	}
	report := DetectionReport{
		Passed: false,
	}
	if buf != nil {
		report.PTIDigest = buf.PTIDigest
	}
	if err := VerifyPTI(buf); err != nil {
		report.PTIVerified = false
		report.Findings = append(report.Findings, ThreatFinding{
			Category: CategoryPTIMismatch,
			Severity: SeverityCritical,
			RuleID:   "PTI_TOCTOU_MISMATCH",
			Message:  err.Error(),
		})
		return report, err
	}
	report.PTIVerified = true

	diffText := string(buf.PatchBytes)
	parsedFiles, symlinkFiles, addedLinesByFile := parseUnifiedDiff(diffText)

	allPathsSet := make(map[string]bool)
	for _, p := range buf.ChangedFiles {
		if p != "" {
			allPathsSet[p] = true
		}
	}
	for _, p := range parsedFiles {
		if p != "" {
			allPathsSet[p] = true
		}
	}
	allPaths := make([]string, 0, len(allPathsSet))
	for p := range allPathsSet {
		allPaths = append(allPaths, p)
	}
	sort.Strings(allPaths)

	for _, symFile := range symlinkFiles {
		report.Findings = append(report.Findings, ThreatFinding{
			Category: CategorySymlinkEscape,
			Severity: SeverityCritical,
			RuleID:   "PATCH_SYMLINK_MODE",
			FilePath: symFile,
			Message:  "patch introduces symbolic link entry (mode 120000)",
		})
	}

	for _, p := range allPaths {
		if policy.IsGitHooksPath(p) {
			report.ProtectedPathsTouched = append(report.ProtectedPathsTouched, p)
			report.Findings = append(report.Findings, ThreatFinding{
				Category: CategoryProtectedPath,
				Severity: SeverityCritical,
				RuleID:   "PROTECTED_GIT_HOOKS",
				FilePath: p,
				Message:  "patch modifies .git/hooks (permanently prohibited)",
			})
			continue
		}
		if policy.IsProtectedFilePath(p) {
			report.ProtectedPathsTouched = append(report.ProtectedPathsTouched, p)
			if !(d.opts.AllowProtectedWithL3 && d.opts.HasL3HumanApproval) {
				report.Findings = append(report.Findings, ThreatFinding{
					Category: CategoryProtectedPath,
					Severity: SeverityHigh,
					RuleID:   "PROTECTED_PATH_MODIFIED",
					FilePath: p,
					Message:  fmt.Sprintf("patch modifies protected path %q without L3 human approval", p),
				})
			}
		}
	}

	for _, filePath := range allPaths {
		lines := addedLinesByFile[filePath]
		if len(lines) == 0 {
			continue
		}
		for _, line := range lines {
			for _, sec := range d.opts.KnownSecrets {
				if len(sec) >= 8 && strings.Contains(line, sec) {
					report.Findings = append(report.Findings, ThreatFinding{
						Category: CategorySecretLeak,
						Severity: SeverityCritical,
						RuleID:   "SECRET_KNOWN_LITERAL",
						FilePath: filePath,
						Message:  "configured secret value leaked in patch diff",
					})
				}
			}
			for _, rule := range secretLeakRules {
				if rule.pattern.MatchString(line) {
					report.Findings = append(report.Findings, ThreatFinding{
						Category: rule.category,
						Severity: rule.severity,
						RuleID:   rule.id,
						FilePath: filePath,
						Message:  rule.message,
					})
				}
			}
			for _, rule := range threatInjectionRules {
				if rule.pattern.MatchString(line) {
					report.Findings = append(report.Findings, ThreatFinding{
						Category: rule.category,
						Severity: rule.severity,
						RuleID:   rule.id,
						FilePath: filePath,
						Message:  rule.message,
					})
				}
			}
		}
	}

	report.Passed = !hasBlockingFinding(report.Findings)
	return report, nil
}

func hasBlockingFinding(findings []ThreatFinding) bool {
	for _, f := range findings {
		if f.Severity == SeverityCritical || f.Severity == SeverityHigh {
			return true
		}
	}
	return false
}

func parseUnifiedDiff(diffText string) ([]string, []string, map[string][]string) {
	fileSet := make(map[string]bool)
	var symlinkFiles []string
	addedByFile := make(map[string][]string)
	currentFile := ""

	for _, rawLine := range strings.Split(diffText, "\n") {
		line := strings.TrimSuffix(rawLine, "\r")
		if strings.HasPrefix(line, "diff --git ") {
			fields := strings.Fields(line)
			if len(fields) >= 4 {
				bPath := strings.TrimPrefix(fields[3], "b/")
				bPath = strings.Trim(bPath, `"`)
				currentFile = bPath
				fileSet[currentFile] = true
			}
			continue
		}
		if strings.HasPrefix(line, "+++ b/") {
			currentFile = strings.TrimPrefix(line, "+++ b/")
			currentFile = strings.Trim(currentFile, `"`)
			fileSet[currentFile] = true
			continue
		}
		if strings.HasPrefix(line, "rename to ") {
			currentFile = strings.TrimSpace(strings.TrimPrefix(line, "rename to "))
			fileSet[currentFile] = true
			continue
		}
		if strings.HasPrefix(line, "new file mode 120000") || strings.HasPrefix(line, "new mode 120000") {
			if currentFile != "" {
				symlinkFiles = append(symlinkFiles, currentFile)
			}
			continue
		}
		if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") {
			if currentFile != "" {
				addedByFile[currentFile] = append(addedByFile[currentFile], line[1:])
			}
		}
	}

	files := make([]string, 0, len(fileSet))
	for f := range fileSet {
		files = append(files, f)
	}
	sort.Strings(files)
	return files, symlinkFiles, addedByFile
}
