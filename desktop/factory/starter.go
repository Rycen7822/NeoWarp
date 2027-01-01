package factory

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Rycen7822/NeoWarp/platform/config"
)

const (
	StarterTemplateStandard = "standard"
	StarterTemplateQuickFix = "quickfix"
)

// StarterAgentChoices returns supported built-in NeoWarp agent IDs for starter factory configs.
func StarterAgentChoices() []string {
	return []string{"antigravity", "codex", "claude", "pi"}
}

// NormalizeStarterAgent maps chat agent aliases to valid neowarp-agent provider names.
func NormalizeStarterAgent(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "agy", "antigravity":
		return "antigravity"
	case "claude":
		return "claude"
	case "pi":
		return "pi"
	case "codex", "", "acp":
		return "codex"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

// StarterAgentDisplayName returns a clean user-facing label for a starter harness agent ID.
func StarterAgentDisplayName(agentID string) string {
	switch strings.ToLower(strings.TrimSpace(agentID)) {
	case "agy", "antigravity":
		return "Antigravity"
	case "codex", "":
		return "Codex"
	case "claude":
		return "Claude"
	case "pi":
		return "Pi"
	default:
		return strings.TrimSpace(agentID)
	}
}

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
	return WriteStarterFactoryFilesWithAgent(rootDir, factoryName, templateID, "codex")
}

// WriteStarterFactoryFilesWithAgent writes starter factory.yaml using the chosen NeoWarp agent.
func WriteStarterFactoryFilesWithAgent(rootDir, factoryName, templateID, agentID string) (bool, error) {
	return WriteStarterFactoryFilesWithOptions(rootDir, factoryName, templateID, agentID, config.LocaleEN)
}

// WriteStarterFactoryFilesWithOptions writes starter factory.yaml and worker files localized to locale.
func WriteStarterFactoryFilesWithOptions(
	rootDir, factoryName, templateID, agentID string,
	locale config.Locale,
) (bool, error) {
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
	harnessType := NormalizeStarterAgent(agentID)
	tpl := strings.ToLower(strings.TrimSpace(templateID))
	if tpl != StarterTemplateQuickFix {
		tpl = StarterTemplateStandard
	}
	zh := locale == config.LocaleZhCN

	var yamlContent string
	if tpl == StarterTemplateQuickFix {
		yamlContent = renderQuickFixFactoryYAML(name, owner, repo, harnessType, zh)
	} else {
		yamlContent = renderStandardFactoryYAML(name, owner, repo, harnessType, zh)
	}

	if err := os.WriteFile(yamlPath, []byte(yamlContent), 0o600); err != nil {
		return false, fmt.Errorf("write factory.yaml: %w", err)
	}
	foremanDoc := "---\nworkerRole: foreman\n---\nCoordinate planning, code reviews, and final verification for this repository.\n"
	engineerDoc := "---\nworkerRole: implement\n---\nImplement the requested task cleanly with focused tests and minimal scope.\n"
	if zh {
		foremanDoc = "---\nworkerRole: foreman\n---\n负责分析需求、制定实现方案、审查代码差异并总结验证结果。\n"
		engineerDoc = "---\nworkerRole: implement\n---\n负责按方案完成最小范围的代码修改并运行相关自动化测试。\n"
	}
	if err := writeStarterFileIfMissing(
		filepath.Join(cleanDir, "workers", "foreman", "worker.md"),
		foremanDoc,
	); err != nil {
		return false, err
	}
	if tpl == StarterTemplateStandard {
		if err := writeStarterFileIfMissing(
			filepath.Join(cleanDir, "workers", "engineer", "worker.md"),
			engineerDoc,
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

func renderStandardFactoryYAML(name, owner, repo, harnessType string, zh bool) string {
	planPrompt := "Analyze the task objective, inspect relevant files, and outline a concise implementation plan."
	implPrompt := "Implement the planned changes cleanly and verify with the closest automated tests."
	reviewPrompt := "Review the diff for correctness, regressions, and edge cases, then summarize verification results."
	if zh {
		planPrompt = "分析任务目标并阅读相关代码文件，制定清晰、最小改动的实现方案。"
		implPrompt = "按方案在独立副本中完成代码修改，并运行最相关的自动化测试验证通过。"
		reviewPrompt = "审查本次代码差异的正确性、回归风险与边界情况，并总结验证结果。"
	}
	return fmt.Sprintf(`schemaVersion: "1.0.0"
name: %s
safetyPreset: balanced
repositories:
  - owner: %s
    name: %s
workerDefaults:
  harness:
    type: %s
blueprint:
  worker: foreman
  onFailure: exit
  maxTotalVisits: 12
  defaultFidelity: compact
  start:
    to: plan
  stages:
    plan:
      displayName: Plan
      kind: prompt
      worker: foreman
      workspaceIsolation: readonly_shared
      maxVisits: 1
      prompt: %q
      to: implement
    implement:
      displayName: Implement
      kind: agent
      worker: engineer
      workspaceIsolation: worktree
      goalGate: true
      maxVisits: 3
      prompt: %q
      to:
        - stage: review
          condition: "outcome == 'succeeded'"
        - stage: implement
          condition: "outcome == 'failed' && stage.visits < 3"
    review:
      displayName: Review
      kind: agent
      worker: foreman
      workspaceIsolation: readonly_shared
      maxVisits: 1
      prompt: %q
      to: end
`, name, owner, repo, harnessType, planPrompt, implPrompt, reviewPrompt)
}

func renderQuickFixFactoryYAML(name, owner, repo, harnessType string, zh bool) string {
	implPrompt := "Implement the requested fix cleanly and run the closest verification tests."
	verifyPrompt := "Summarize the code changes, verification results, and any remaining risks."
	if zh {
		implPrompt = "在独立副本中完成指定问题修复，并运行最相关的自动化验证测试。"
		verifyPrompt = "总结本次代码改动、测试验证结果以及仍需关注的边界风险。"
	}
	return fmt.Sprintf(`schemaVersion: "1.0.0"
name: %s
safetyPreset: balanced
repositories:
  - owner: %s
    name: %s
workerDefaults:
  harness:
    type: %s
blueprint:
  worker: foreman
  onFailure: exit
  maxTotalVisits: 8
  defaultFidelity: compact
  start:
    to: implement
  stages:
    implement:
      displayName: Implement
      kind: agent
      worker: foreman
      workspaceIsolation: worktree
      goalGate: true
      maxVisits: 2
      prompt: %q
      to: verify
    verify:
      displayName: Verify
      kind: prompt
      worker: foreman
      workspaceIsolation: readonly_shared
      maxVisits: 1
      prompt: %q
      to: end
`, name, owner, repo, harnessType, implPrompt, verifyPrompt)
}
