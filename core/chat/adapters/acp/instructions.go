package acp

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"unicode/utf8"

	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	"github.com/Rycen7822/NeoWarp/platform/pathguard"
)

const (
	managedBlockBegin = "<!-- neowarp:begin -->"
	managedBlockEnd   = "<!-- neowarp:end -->"
)

var (
	reSpoofedManagedBlock = regexp.MustCompile(`(?i)<!--\s*neowarp:(?:begin|end)\s*-->`)
	reStandaloneMarker    = regexp.MustCompile(`(?m)^<!-- neowarp:(begin|end) -->\r?$`)
)

var ErrInstructionsUnsupported = errors.New("acp: agent cannot accept standing instructions")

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

type InstructionSpec struct {
	Strategy        InstructionStrategy
	EachStart       bool
	Target          string
	ExtraEnv        map[string]string
	RequiresInitCap bool
}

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

var acpWSLDistroRootFunc = func(distro string) string {
	return `\\wsl.localhost\` + distro
}

// PrepareInstructionLaunch materializes any launch-time files, args, or env
// variables required to deliver standing instructions for spec.
func PrepareInstructionLaunch(
	spec LaunchSpec,
	scratchDir, cwd, text string,
	env map[string]string,
) (*InstructionLaunch, error) {
	return PrepareInstructionLaunchForWSL(spec, scratchDir, cwd, text, env, "")
}

// PrepareInstructionLaunchForWSL materializes standing instructions for spec,
// translating scratch and workspace paths across the host/WSL boundary when wslDistro is set.
func PrepareInstructionLaunchForWSL(
	spec LaunchSpec,
	scratchDir, cwd, text string,
	env map[string]string,
	wslDistro string,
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
	distro := strings.TrimSpace(wslDistro)

	switch inst.Strategy {
	case InstructionArgFileEq:
		filePath, release, err := writeScratchInstructionFile(scratchDir, "instructions.md", text)
		if err != nil {
			return nil, err
		}
		guestPath := acpGuestPath(filePath, distro)
		return &InstructionLaunch{
			Args:    []string{inst.Target + "=" + guestPath},
			Release: release,
		}, nil

	case InstructionArgFilePair:
		filePath, release, err := writeScratchInstructionFile(scratchDir, "instructions.md", text)
		if err != nil {
			return nil, err
		}
		guestPath := acpGuestPath(filePath, distro)
		return &InstructionLaunch{
			Args:    []string{inst.Target, guestPath},
			Release: release,
		}, nil

	case InstructionInlineConfigEnv:
		filePath, release, err := writeScratchInstructionFile(scratchDir, "instructions.md", text)
		if err != nil {
			return nil, err
		}
		guestPath := acpGuestPath(filePath, distro)
		merged, err := mergeInlineConfigInstructions(lookupEnvValue(env, inst.Target, distro), guestPath)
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
		guestDir := acpGuestPath(dir, distro)
		if strings.ContainsRune(guestDir, ',') {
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
		val := guestDir
		if inherited := strings.TrimSpace(lookupEnvValue(env, inst.Target, distro)); inherited != "" {
			val = inherited + "," + guestDir
		}
		return &InstructionLaunch{
			Env:     map[string]string{inst.Target: val},
			Release: release,
		}, nil

	case InstructionWorkspaceFile:
		target, err := resolveWorkspaceInstructionTarget(cwd, inst.Target, distro)
		if err != nil {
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
		maps.Copy(extra, inst.ExtraEnv)
		return &InstructionLaunch{Env: extra}, nil

	case InstructionAroundSessionOpen:
		target, err := resolveWorkspaceInstructionTarget(cwd, inst.Target, distro)
		if err != nil {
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
		guestPluginPath := acpGuestPath(pluginPath, distro)
		guestPatchPath := acpGuestPath(patchPath, distro)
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
					{"id": "neowarp-instructions", "name": guestPluginPath},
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
			Args:    []string{inst.Target, guestPatchPath},
			Release: release,
		}, nil

	default:
		return nil, fmt.Errorf("%w: unknown strategy %q", ErrInstructionsUnsupported, inst.Strategy)
	}
}

func acpGuestPath(hostPath, wslDistro string) string {
	clean := strings.TrimSpace(hostPath)
	distro := strings.TrimSpace(wslDistro)
	if clean == "" || distro == "" {
		return clean
	}
	if u, ok := wspath.ParseWSLUNC(clean); ok && strings.EqualFold(u.Distro, distro) {
		return u.LinuxPath
	}
	stripped := pathguard.StripWinExtendedPrefix(clean)
	if len(stripped) >= 2 && stripped[1] == ':' &&
		((stripped[0] >= 'A' && stripped[0] <= 'Z') || (stripped[0] >= 'a' && stripped[0] <= 'z')) {
		drive := strings.ToLower(stripped[:1])
		rest := strings.ReplaceAll(stripped[2:], `\`, "/")
		if rest != "" && !strings.HasPrefix(rest, "/") {
			rest = "/" + rest
		}
		return path.Clean("/mnt/" + drive + rest)
	}
	return clean
}

func resolveWorkspaceInstructionTarget(cwd, relTarget, wslDistro string) (string, error) {
	var (
		root string
		err  error
	)
	if wslDistro != "" {
		root, err = resolveWSLWorkspaceHostRoot(cwd, wslDistro)
	} else {
		root, err = pathguard.ResolveRootDir(cwd, "acp workspace cwd")
	}
	if err != nil {
		return "", err
	}
	target := filepath.Join(root, filepath.FromSlash(relTarget))
	if !pathguard.IsStrictlyWithinRoot(root, target) {
		return "", fmt.Errorf("%w: %s escapes cwd", pathguard.ErrTraversal, relTarget)
	}
	if err := ensureNoSymlinkPath(root, target); err != nil {
		return "", err
	}
	return target, nil
}

func resolveWSLWorkspaceHostRoot(cwd, wslDistro string) (string, error) {
	distro := strings.TrimSpace(wslDistro)
	if distro == "" || strings.ContainsAny(distro, `/\:`+"\x00\r\n") || distro == "." || distro == ".." {
		return "", fmt.Errorf("%w: invalid wsl distro %q", pathguard.ErrInvalidRoot, wslDistro)
	}
	trimmed := strings.TrimSpace(cwd)
	if trimmed == "" {
		return "", fmt.Errorf("%w: acp workspace cwd is required", pathguard.ErrInvalidRoot)
	}
	if strings.ContainsAny(trimmed, "\x00\r\n") {
		return "", fmt.Errorf("%w: acp workspace cwd contains control characters", pathguard.ErrTraversal)
	}
	for _, seg := range strings.Split(strings.ReplaceAll(trimmed, `\`, "/"), "/") {
		if seg == ".." {
			return "", fmt.Errorf("%w: acp workspace cwd %q contains traversal", pathguard.ErrTraversal, cwd)
		}
	}

	linuxCWD := ""
	if u, ok := wspath.ParseWSLUNC(trimmed); ok {
		if !strings.EqualFold(u.Distro, distro) {
			return "", fmt.Errorf("%w: acp workspace cwd %q belongs to another wsl distro", pathguard.ErrTraversal, cwd)
		}
		linuxCWD = u.LinuxPath
	} else if strings.HasPrefix(trimmed, "/") {
		linuxCWD = path.Clean(trimmed)
	} else {
		return "", fmt.Errorf("%w: wsl acp workspace cwd %q must be a POSIX path", pathguard.ErrInvalidRoot, cwd)
	}
	if linuxCWD == "" || linuxCWD == "/" {
		return "", fmt.Errorf("%w: wsl acp workspace cwd %q cannot be root", pathguard.ErrInvalidRoot, cwd)
	}

	if runtime.GOOS == "windows" {
		if hostMount, ok := wslMountPathToWindows(linuxCWD); ok {
			return pathguard.ResolveRootDir(hostMount, "acp workspace cwd")
		}
	}

	wslRoot := filepath.Clean(acpWSLDistroRootFunc(distro))
	rel := strings.TrimPrefix(linuxCWD, "/")
	hostDir := filepath.Clean(filepath.Join(wslRoot, filepath.FromSlash(rel)))
	if !pathguard.IsStrictlyWithinRoot(wslRoot, hostDir) {
		return "", fmt.Errorf("%w: wsl acp workspace cwd %q escapes distro root", pathguard.ErrTraversal, cwd)
	}
	if resolved, err := pathguard.ResolveRootDir(hostDir, "acp workspace cwd"); err == nil {
		return resolved, nil
	} else if !wspath.IsWSLUNC(hostDir) {
		return "", err
	}
	info, lerr := os.Lstat(hostDir)
	if lerr != nil {
		return "", fmt.Errorf("%w: stat acp workspace cwd %q: %w", pathguard.ErrInvalidRoot, cwd, lerr)
	}
	if pathguard.IsSymlinkOrReparsePoint(info) {
		return "", fmt.Errorf("%w: acp workspace cwd %q is a symlink", pathguard.ErrTraversal, cwd)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%w: acp workspace cwd %q must be a directory", pathguard.ErrInvalidRoot, cwd)
	}
	return hostDir, nil
}

func wslMountPathToWindows(linuxPath string) (string, bool) {
	if !strings.HasPrefix(linuxPath, "/mnt/") || len(linuxPath) < 6 {
		return "", false
	}
	b := linuxPath[5]
	if !((b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')) {
		return "", false
	}
	if len(linuxPath) == 6 {
		return strings.ToUpper(string(b)) + `:\`, true
	}
	if linuxPath[6] != '/' {
		return "", false
	}
	return strings.ToUpper(string(b)) + ":" + filepath.FromSlash(linuxPath[6:]), true
}

func createScratchInstructionDir(base string) (string, func(), error) {
	dir, err := cleanTempSubdir(base, "neowarp-acp-inst-*")
	if err != nil {
		return "", nil, err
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

func lookupEnvValue(env map[string]string, key, wslDistro string) string {
	if v, ok := env[key]; ok {
		return v
	}
	if strings.TrimSpace(wslDistro) != "" {
		return ""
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
