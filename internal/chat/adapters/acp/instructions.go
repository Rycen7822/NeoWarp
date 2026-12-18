package acp

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/internal/pathguard"
)

const (
	managedBlockBegin = "<!-- neowarp:begin -->"
	managedBlockEnd   = "<!-- neowarp:end -->"
)

var (
	reSpoofedManagedBlock = regexp.MustCompile(`(?i)<!--\s*neowarp:(?:begin|end)\s*-->`)
	reStandaloneMarker    = regexp.MustCompile(`(?m)^<!-- neowarp:(begin|end) -->\r?$`)
)

// ErrInstructionsUnsupported indicates the ACP CLI or its initialize response
// cannot accept standing instructions via its configured delivery strategy.
var ErrInstructionsUnsupported = errors.New("acp: agent cannot accept standing instructions")

// InstructionStrategy classifies how an ACP CLI receives standing system instructions.
type InstructionStrategy string

const (
	InstructionSessionMeta       InstructionStrategy = "session-meta"
	InstructionArgFileEq         InstructionStrategy = "arg-file-eq"
	InstructionArgFilePair       InstructionStrategy = "arg-file-pair"
	InstructionInlineConfigEnv   InstructionStrategy = "inline-config-env"
	InstructionEnvDirFile        InstructionStrategy = "env-dir-file"
	InstructionWorkspaceFile     InstructionStrategy = "workspace-file"
	InstructionAroundSessionOpen InstructionStrategy = "around-session-open"
	InstructionPatchPlugin       InstructionStrategy = "patch-plugin"
)

// InstructionSpec declaratively specifies how a LaunchSpec delivers standing instructions.
type InstructionSpec struct {
	Strategy        InstructionStrategy
	EachStart       bool
	Target          string
	ExtraEnv        map[string]string
	RequiresInitCap bool
}

// InstructionLaunch holds CLI args, environment overrides, session metadata,
// and cleanup hooks synthesized for one ACP launch with standing instructions.
type InstructionLaunch struct {
	Args        []string
	Env         map[string]string
	SessionMeta map[string]any
	Release     func()
}

// AntigravityTakesSystemPrompt reports whether agy's initialize response
// advertises _meta.antigravity.systemPrompt.append == true.
func AntigravityTakesSystemPrompt(initResp map[string]any) bool {
	if initResp == nil {
		return false
	}
	caps, _ := initResp["agentCapabilities"].(map[string]any)
	meta, _ := caps["_meta"].(map[string]any)
	agy, _ := meta["antigravity"].(map[string]any)
	sp, _ := agy["systemPrompt"].(map[string]any)
	appendOK, _ := sp["append"].(bool)
	return appendOK
}

// BuildSessionMetaForInstructions builds the session/new `_meta` payload for
// CLIs using InstructionSessionMeta (antigravity, grok, kiro).
func BuildSessionMetaForInstructions(
	spec LaunchSpec,
	initResp map[string]any,
	text string,
) (map[string]any, error) {
	if strings.TrimSpace(text) == "" || spec.Instructions.Strategy != InstructionSessionMeta {
		return nil, nil
	}
	switch spec.Agent {
	case "antigravity":
		if spec.Instructions.RequiresInitCap && !AntigravityTakesSystemPrompt(initResp) {
			return nil, fmt.Errorf("%w: antigravity missing systemPrompt.append capability", ErrInstructionsUnsupported)
		}
		return map[string]any{
			"antigravity": map[string]any{
				"systemPrompt": map[string]any{
					"append": text,
				},
			},
		}, nil
	case "grok":
		return map[string]any{"rules": text}, nil
	case "kiro":
		return map[string]any{
			"kiro": map[string]any{
				"steering": []map[string]any{
					{
						"name":      "neowarp",
						"inclusion": "always",
						"content":   text,
					},
				},
			},
		}, nil
	default:
		return nil, fmt.Errorf("%w: unsupported session-meta target for %s", ErrInstructionsUnsupported, spec.Agent)
	}
}

// PrepareInstructionLaunch materializes any launch-time files, args, or env
// variables required to deliver standing instructions for spec.
func PrepareInstructionLaunch(
	spec LaunchSpec,
	scratchDir, cwd, text string,
	env map[string]string,
) (*InstructionLaunch, error) {
	if strings.TrimSpace(text) == "" {
		return nil, nil
	}
	inst := spec.Instructions
	if inst.Strategy == "" {
		return nil, fmt.Errorf("%w: %s has no instruction strategy", ErrInstructionsUnsupported, spec.Agent)
	}
	if inst.Strategy == InstructionSessionMeta {
		return &InstructionLaunch{}, nil
	}

	switch inst.Strategy {
	case InstructionArgFileEq:
		filePath, release, err := writeScratchInstructionFile(scratchDir, "instructions.md", text)
		if err != nil {
			return nil, err
		}
		return &InstructionLaunch{
			Args:    []string{inst.Target + "=" + filePath},
			Release: release,
		}, nil

	case InstructionArgFilePair:
		filePath, release, err := writeScratchInstructionFile(scratchDir, "instructions.md", text)
		if err != nil {
			return nil, err
		}
		return &InstructionLaunch{
			Args:    []string{inst.Target, filePath},
			Release: release,
		}, nil

	case InstructionInlineConfigEnv:
		filePath, release, err := writeScratchInstructionFile(scratchDir, "instructions.md", text)
		if err != nil {
			return nil, err
		}
		merged, err := mergeInlineConfigInstructions(lookupEnvValue(env, inst.Target), filePath)
		if err != nil {
			release()
			return nil, err
		}
		return &InstructionLaunch{
			Env:     map[string]string{inst.Target: merged},
			Release: release,
		}, nil

	case InstructionEnvDirFile:
		dir, release, err := createScratchInstructionDir(scratchDir)
		if err != nil {
			return nil, err
		}
		if strings.ContainsRune(dir, ',') {
			release()
			return nil, fmt.Errorf("%w: instruction directory contains comma", ErrInstructionsUnsupported)
		}
		target := filepath.Join(dir, ".github", "instructions", "neowarp.instructions.md")
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			release()
			return nil, err
		}
		content := "---\napplyTo: \"**\"\n---\n" + text + "\n"
		if err := pathguard.WriteFileAtomic(target, []byte(content), 0o600); err != nil {
			release()
			return nil, err
		}
		val := dir
		if inherited := strings.TrimSpace(lookupEnvValue(env, inst.Target)); inherited != "" {
			val = inherited + "," + dir
		}
		return &InstructionLaunch{
			Env:     map[string]string{inst.Target: val},
			Release: release,
		}, nil

	case InstructionWorkspaceFile:
		root, err := pathguard.ResolveRootDir(cwd, "acp workspace cwd")
		if err != nil {
			return nil, err
		}
		target := filepath.Join(root, filepath.FromSlash(inst.Target))
		if !pathguard.IsStrictlyWithinRoot(root, target) {
			return nil, fmt.Errorf("%w: %s escapes cwd", pathguard.ErrTraversal, inst.Target)
		}
		if err := ensureNoSymlinkPath(root, target); err != nil {
			return nil, err
		}
		var existing *string
		if raw, rerr := os.ReadFile(target); rerr == nil {
			if !utf8.Valid(raw) {
				return nil, fmt.Errorf("%w: existing %s is not valid UTF-8", ErrInstructionsUnsupported, inst.Target)
			}
			s := string(raw)
			existing = &s
		} else if !errors.Is(rerr, os.ErrNotExist) {
			return nil, rerr
		}
		merged := mergeWorkspaceInstructionText(existing, text, spec.Agent)
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return nil, err
		}
		if err := pathguard.WriteFileAtomic(target, []byte(merged), 0o600); err != nil {
			return nil, err
		}
		extra := make(map[string]string, len(inst.ExtraEnv))
		for k, v := range inst.ExtraEnv {
			extra[k] = v
		}
		return &InstructionLaunch{Env: extra}, nil

	case InstructionAroundSessionOpen:
		root, err := pathguard.ResolveRootDir(cwd, "acp workspace cwd")
		if err != nil {
			return nil, err
		}
		target := filepath.Join(root, filepath.FromSlash(inst.Target))
		if !pathguard.IsStrictlyWithinRoot(root, target) {
			return nil, fmt.Errorf("%w: %s escapes cwd", pathguard.ErrTraversal, inst.Target)
		}
		if err := ensureNoSymlinkPath(root, target); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return nil, err
		}
		content := "---\nalwaysApply: true\n---\n" + text + "\n"
		if err := pathguard.WriteFileAtomic(target, []byte(content), 0o600); err != nil {
			return nil, err
		}
		return &InstructionLaunch{
			Release: func() { _ = os.Remove(target) },
		}, nil

	case InstructionPatchPlugin:
		dir, release, err := createScratchInstructionDir(scratchDir)
		if err != nil {
			return nil, err
		}
		pluginPath := filepath.Join(dir, "neowarp-instructions.mjs")
		patchPath := filepath.Join(dir, "neowarp-instructions.patch.json")
		encodedText, err := json.Marshal(text)
		if err != nil {
			release()
			return nil, err
		}
		plugin := fmt.Sprintf(
			"export const inject = ['systemPrompt']\nexport function apply(ctx) {\n"+
				"  ctx.systemPrompt.section({ name: 'neowarp-instructions', order: 900, text: %s, interpolate: false })\n}\n",
			string(encodedText),
		)
		patchBytes, err := json.Marshal([]map[string]any{
			{
				"insert": []map[string]any{
					{"id": "neowarp-instructions", "name": pluginPath},
				},
			},
		})
		if err != nil {
			release()
			return nil, err
		}
		if err := pathguard.WriteFileAtomic(pluginPath, []byte(plugin), 0o600); err != nil {
			release()
			return nil, err
		}
		if err := pathguard.WriteFileAtomic(patchPath, patchBytes, 0o600); err != nil {
			release()
			return nil, err
		}
		return &InstructionLaunch{
			Args:    []string{inst.Target, patchPath},
			Release: release,
		}, nil

	default:
		return nil, fmt.Errorf("%w: unknown strategy %q", ErrInstructionsUnsupported, inst.Strategy)
	}
}

func createScratchInstructionDir(base string) (string, func(), error) {
	dir, err := os.MkdirTemp(base, "neowarp-acp-inst-*")
	if err != nil {
		return "", nil, err
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	return dir, func() { _ = os.RemoveAll(dir) }, nil
}

func writeScratchInstructionFile(base, name, text string) (string, func(), error) {
	dir, release, err := createScratchInstructionDir(base)
	if err != nil {
		return "", nil, err
	}
	target := filepath.Join(dir, name)
	if err := pathguard.WriteFileAtomic(target, []byte(text), 0o600); err != nil {
		release()
		return "", nil, err
	}
	return target, release, nil
}

func lookupEnvValue(env map[string]string, key string) string {
	if v, ok := env[key]; ok {
		return v
	}
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return ""
}

func managedWorkspaceHeader(agent string) string {
	return fmt.Sprintf("<!-- NeoWarp writes this file for %s chats in this folder; edits are replaced. -->", agent)
}

func mergeWorkspaceInstructionText(existing *string, rawText, agent string) string {
	clean := rawText
	for {
		next := reSpoofedManagedBlock.ReplaceAllString(clean, "")
		if next == clean {
			break
		}
		clean = next
	}
	header := managedWorkspaceHeader(agent)
	if existing == nil || strings.HasPrefix(*existing, header) {
		return header + "\n\n" + clean + "\n"
	}
	block := managedBlockBegin + "\n" + clean + "\n" + managedBlockEnd
	if start, end, ok := findManagedBlockRange(*existing); ok {
		return (*existing)[:start] + block + (*existing)[end:]
	}
	return strings.TrimRight(*existing, " \t\r\n") + "\n\n" + block + "\n"
}

func findManagedBlockRange(existing string) (int, int, bool) {
	marks := reStandaloneMarker.FindAllStringSubmatchIndex(existing, -1)
	if len(marks) < 2 {
		return 0, 0, false
	}
	for i := len(marks) - 2; i >= 0; i-- {
		k1 := existing[marks[i][2]:marks[i][3]]
		k2 := existing[marks[i+1][2]:marks[i+1][3]]
		if k1 == "begin" && k2 == "end" {
			return marks[i][0], marks[i+1][1], true
		}
	}
	return 0, 0, false
}

func ensureNoSymlinkPath(root, target string) error {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return err
	}
	cur := root
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if seg == "" || seg == "." {
			continue
		}
		cur = filepath.Join(cur, seg)
		info, lerr := os.Lstat(cur)
		if errors.Is(lerr, os.ErrNotExist) {
			return nil
		}
		if lerr != nil {
			return lerr
		}
		if pathguard.IsSymlinkOrReparsePoint(info) {
			return fmt.Errorf("%w: %s is a symlink", pathguard.ErrTraversal, seg)
		}
	}
	return nil
}

func mergeInlineConfigInstructions(existing, filePath string) (string, error) {
	doc := map[string]any{}
	trimmed := strings.TrimSpace(existing)
	if trimmed != "" {
		if err := json.Unmarshal([]byte(trimmed), &doc); err != nil || doc == nil {
			return "", fmt.Errorf("%w: existing inline config is not a JSON object", ErrInstructionsUnsupported)
		}
	}
	var list []any
	if raw, exists := doc["instructions"]; exists {
		arr, ok := raw.([]any)
		if !ok {
			return "", fmt.Errorf("%w: existing inline config instructions field is not an array", ErrInstructionsUnsupported)
		}
		list = append(list, arr...)
	}
	already := false
	for _, item := range list {
		if s, ok := item.(string); ok && s == filePath {
			already = true
			break
		}
	}
	if !already {
		list = append(list, filePath)
	}
	doc["instructions"] = list
	out, err := json.Marshal(doc)
	if err != nil {
		return "", err
	}
	return string(out), nil
}
