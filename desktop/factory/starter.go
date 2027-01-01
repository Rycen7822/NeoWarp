package factory

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	StarterTemplateStandard = "standard"
	StarterTemplateQuickFix = "quickfix"
)

// DirInspection summarizes local directory readiness for connecting a Software Factory.
type DirInspection struct {
	Path            string
	Exists          bool
	IsDir           bool
	HasFactoryYAML  bool
	IsGitRepo       bool
	FactoryNameHint string
}

var (
	reYAMLNameLine   = regexp.MustCompile(`(?m)^name\s*:\s*["']?([^"'\r\n#]+)["']?`)
	reGitRemoteHTTPS = regexp.MustCompile(`(?i)url\s*=\s*https?://[^/]+/([^/\s]+)/([^/\s]+?)(?:\.git)?\s*$`)
	reGitRemoteSSH   = regexp.MustCompile(`(?i)url\s*=\s*[^@\s]+@[^:\s]+:([^/\s]+)/([^/\s]+?)(?:\.git)?\s*$`)
)

// InspectFactoryDir checks whether dir exists and already contains a factory.yaml file.
func InspectFactoryDir(dir string) DirInspection {
	clean := strings.TrimSpace(dir)
	out := DirInspection{Path: clean}
	if clean == "" {
		return out
	}
	info, err := os.Stat(clean)
	if err != nil {
		return out
	}
	out.Exists = true
	out.IsDir = info.IsDir()
	if !out.IsDir {
		return out
	}
	if _, err := os.Stat(filepath.Join(clean, ".git")); err == nil {
		out.IsGitRepo = true
	}
	raw, err := os.ReadFile(filepath.Join(clean, "factory.yaml"))
	if err == nil {
		out.HasFactoryYAML = true
		if m := reYAMLNameLine.FindSubmatch(raw); len(m) == 2 {
			out.FactoryNameHint = strings.TrimSpace(string(m[1]))
		}
	}
	return out
}

// WriteStarterFactoryFiles writes a valid starter factory.yaml and worker files when absent.
func WriteStarterFactoryFiles(rootDir, factoryName, templateID string) (bool, error) {
	cleanDir := strings.TrimSpace(rootDir)
	if cleanDir == "" {
		return false, fmt.Errorf("repository directory is required")
	}
	info, err := os.Stat(cleanDir)
	if err != nil || !info.IsDir() {
		return false, fmt.Errorf("repository directory does not exist: %s", cleanDir)
	}
	yamlPath := filepath.Join(cleanDir, "factory.yaml")
	if _, err := os.Stat(yamlPath); err == nil {
		return false, nil
	}

	name := sanitizeYAMLIdentifier(firstNonEmpty(factoryName, filepath.Base(cleanDir), "my-factory"))
	owner, repo := inferRepoOwnerAndName(cleanDir, name)
	tpl := strings.ToLower(strings.TrimSpace(templateID))
	if tpl != StarterTemplateQuickFix {
		tpl = StarterTemplateStandard
	}

	var yamlContent string
	if tpl == StarterTemplateQuickFix {
		yamlContent = renderQuickFixFactoryYAML(name, owner, repo)
	} else {
		yamlContent = renderStandardFactoryYAML(name, owner, repo)
	}

	if err := os.WriteFile(yamlPath, []byte(yamlContent), 0o600); err != nil {
		return false, fmt.Errorf("write factory.yaml: %w", err)
	}
	if err := writeStarterFileIfMissing(
		filepath.Join(cleanDir, "workers", "foreman", "worker.md"),
		"---\nworkerRole: foreman\n---\nCoordinate planning, code reviews, and final verification for this repository.\n",
	); err != nil {
		return false, err
	}
	if tpl == StarterTemplateStandard {
		if err := writeStarterFileIfMissing(
			filepath.Join(cleanDir, "workers", "engineer", "worker.md"),
			"---\nworkerRole: implement\n---\nImplement the requested task cleanly with focused tests and minimal scope.\n",
		); err != nil {
			return false, err
		}
	}
	return true, nil
}

func writeStarterFileIfMissing(path, content string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create starter directory: %w", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return fmt.Errorf("write starter file %s: %w", filepath.Base(path), err)
	}
	return nil
}

func sanitizeYAMLIdentifier(raw string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.TrimSpace(raw) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-':
			b.WriteRune(r)
			prevDash = false
		case !prevDash && b.Len() > 0:
			b.WriteByte('-')
			prevDash = true
		}
	}
	clean := strings.Trim(b.String(), "-_")
	if clean == "" {
		return "neowarp-factory"
	}
	return clean
}

func inferRepoOwnerAndName(rootDir, fallbackName string) (string, string) {
	raw, err := os.ReadFile(filepath.Join(rootDir, ".git", "config"))
	if err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if m := reGitRemoteHTTPS.FindStringSubmatch(line); len(m) == 3 {
				return sanitizeYAMLIdentifier(m[1]), sanitizeYAMLIdentifier(m[2])
			}
			if m := reGitRemoteSSH.FindStringSubmatch(line); len(m) == 3 {
				return sanitizeYAMLIdentifier(m[1]), sanitizeYAMLIdentifier(m[2])
			}
		}
	}
	return "local", sanitizeYAMLIdentifier(firstNonEmpty(filepath.Base(rootDir), fallbackName))
}

func renderStandardFactoryYAML(name, owner, repo string) string {
	return fmt.Sprintf(`schemaVersion: "1.0.0"
name: %s
safetyPreset: balanced
repositories:
  - owner: %s
    name: %s
workerDefaults:
  harness:
    type: acp
    model: default
blueprint:
  worker: foreman
  onFailure: exit
  maxTotalVisits: 12
  defaultFidelity: compact
  start:
    to: plan
  stages:
    plan:
      kind: prompt
      worker: foreman
      prompt: "Analyze the task objective, inspect relevant files, and outline a concise implementation plan."
      to: implement
    implement:
      kind: agent
      worker: engineer
      goalGate: true
      maxVisits: 3
      prompt: "Implement the planned changes cleanly and verify with the closest automated tests."
      to:
        - stage: review
          condition: "outcome == 'succeeded'"
        - stage: implement
          condition: "outcome == 'failed' && stage.visits < 3"
    review:
      kind: agent
      worker: foreman
      prompt: "Review the diff for correctness, regressions, and edge cases, then summarize verification results."
      to: end
`, name, owner, repo)
}

func renderQuickFixFactoryYAML(name, owner, repo string) string {
	return fmt.Sprintf(`schemaVersion: "1.0.0"
name: %s
safetyPreset: balanced
repositories:
  - owner: %s
    name: %s
workerDefaults:
  harness:
    type: acp
    model: default
blueprint:
  worker: foreman
  onFailure: exit
  maxTotalVisits: 8
  defaultFidelity: compact
  start:
    to: implement
  stages:
    implement:
      kind: agent
      worker: foreman
      goalGate: true
      maxVisits: 2
      prompt: "Implement the requested fix cleanly and run the closest verification tests."
      to: verify
    verify:
      kind: prompt
      worker: foreman
      prompt: "Summarize the code changes, verification results, and any remaining risks."
      to: end
`, name, owner, repo)
}
