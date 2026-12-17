package acp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/adapters"
	"github.com/Rycen7822/NeoWarp/internal/chat/catalog"
	"github.com/Rycen7822/NeoWarp/internal/chat/procspawn"
)

const (
	// AntigravityMinVersion is the oldest compatible host agy ACP server release.
	AntigravityMinVersion = "1.5.5"
	// AgySkipPermissionsFlag is the exact full-access CLI flag for agy acp.
	AgySkipPermissionsFlag = "--dangerously-skip-permissions"
	// AntigravityServerName is the expected agentInfo.name from agy acp initialize.
	AntigravityServerName = "Antigravity ACP Server"
)

var (
	antigravityEffortOrder = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}
	antigravityEffortSet   = map[string]bool{
		"none": true, "minimal": true, "low": true, "medium": true,
		"high": true, "xhigh": true, "max": true,
	}
	reWinDrivePrefix = regexp.MustCompile(`^[A-Za-z]:[\\/]`)
	reAgyParenLabel  = regexp.MustCompile(`\s*\(([^()]+)\)$`)
)

// AntigravityProbeTimeout returns 15s on Windows (cold agy.exe start) and 5s elsewhere.
func AntigravityProbeTimeout(goos string) time.Duration {
	if goos == "windows" {
		return 15 * time.Second
	}
	return 5 * time.Second
}

// IsCompatibleAntigravityServer verifies agy's initialize response matches
// Antigravity ACP Server >= 1.5.5 and protocolVersion == 1.
func IsCompatibleAntigravityServer(initResp map[string]any) bool {
	if initResp == nil {
		return false
	}
	pv, ok := initResp["protocolVersion"].(float64)
	if !ok || int(pv) != 1 {
		return false
	}
	info, ok := initResp["agentInfo"].(map[string]any)
	if !ok {
		return false
	}
	name, _ := info["name"].(string)
	ver, _ := info["version"].(string)
	if name != AntigravityServerName || adapters.ExtractVersion(ver) == "" {
		return false
	}
	return adapters.CompareVersions(ver, AntigravityMinVersion) >= 0
}

// AntigravitySessionStoreArgs returns both --gemini-dir and --app-data-dir when
// session isolation is configured so agy joins --app-data-dir beneath --gemini-dir.
func AntigravitySessionStoreArgs(geminiDir, appDataDir string) []string {
	g := strings.TrimSpace(geminiDir)
	a := strings.TrimSpace(appDataDir)
	if g == "" || a == "" {
		return nil
	}
	return []string{"--gemini-dir", g, "--app-data-dir", a}
}

// IsWindowsWSLUncPath reports whether p is a Windows WSL UNC path.
func IsWindowsWSLUncPath(p, goos string) bool {
	if goos != "windows" {
		return false
	}
	s := stripWinLongPrefix(strings.TrimSpace(p))
	lower := strings.ToLower(strings.ReplaceAll(s, "/", `\`))
	return strings.HasPrefix(lower, `\\wsl$\`) || strings.HasPrefix(lower, `\\wsl.localhost\`)
}

// ResolveAntigravityProcessCwd keeps agy.exe's OS working directory on a local
// Windows drive when workspace cwd is a WSL UNC path so Windows Credential
// Manager stays enabled while ACP session/new still receives the UNC path.
func ResolveAntigravityProcessCwd(cwd string, env []string, goos string) string {
	if !IsWindowsWSLUncPath(cwd, goos) {
		return cwd
	}
	var candidates []string
	if up, ok := procspawn.EnvLookup(env, "USERPROFILE", true); ok && strings.TrimSpace(up) != "" {
		candidates = append(candidates, strings.TrimSpace(up))
	}
	hd, okD := procspawn.EnvLookup(env, "HOMEDRIVE", true)
	hp, okP := procspawn.EnvLookup(env, "HOMEPATH", true)
	if okD && okP && strings.TrimSpace(hd) != "" && strings.TrimSpace(hp) != "" {
		candidates = append(candidates, strings.TrimSpace(hd)+strings.TrimSpace(hp))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates, home)
	}
	if tmp := os.TempDir(); tmp != "" {
		candidates = append(candidates, tmp)
	}
	for _, cand := range candidates {
		stripped := stripWinLongPrefix(cand)
		if !reWinDrivePrefix.MatchString(stripped) || IsWindowsWSLUncPath(stripped, goos) {
			continue
		}
		if st, err := os.Stat(stripped); err == nil && st.IsDir() {
			return stripped
		}
	}
	for _, cand := range candidates {
		stripped := stripWinLongPrefix(cand)
		if reWinDrivePrefix.MatchString(stripped) && !IsWindowsWSLUncPath(stripped, goos) {
			return stripped
		}
	}
	return cwd
}

func stripWinLongPrefix(p string) string {
	if strings.HasPrefix(p, `\\?\UNC\`) {
		return `\\` + p[len(`\\?\UNC\`):]
	}
	return strings.TrimPrefix(p, `\\?\`)
}

// EscapeAntigravityContextCommands inserts a zero-width space after a slash
// command token at start-of-string or after whitespace while preserving paths.
func EscapeAntigravityContextCommands(text string) string {
	if !strings.ContainsRune(text, '/') {
		return text
	}
	var b strings.Builder
	b.Grow(len(text) + 8)
	runes := []rune(text)
	for i := 0; i < len(runes); i++ {
		if runes[i] == '/' && (i == 0 || isAgySpace(runes[i-1])) {
			j := i + 1
			hasWord := false
			hasInnerSlash := false
			for j < len(runes) && !isAgySpace(runes[j]) {
				if runes[j] == '/' {
					hasInnerSlash = true
					break
				}
				hasWord = true
				j++
			}
			if hasWord && !hasInnerSlash {
				b.WriteString("/\u200b")
				continue
			}
		}
		b.WriteRune(runes[i])
	}
	return b.String()
}

func isAgySpace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\v' || r == '\f' || r == '\u0085'
}

// ExtractSecurityWarning checks ACP session/request_permission option metadata
// for agy.security.warning notices that must never be silently auto-approved.
func ExtractSecurityWarning(params json.RawMessage) string {
	var req struct {
		Options []struct {
			Meta map[string]any `json:"_meta"`
		} `json:"options"`
	}
	if err := json.Unmarshal(params, &req); err != nil {
		return ""
	}
	for _, opt := range req.Options {
		raw, ok := opt.Meta["agy.security.warning"].(map[string]any)
		if !ok {
			continue
		}
		if msg, ok := raw["message"].(string); ok && strings.TrimSpace(msg) != "" {
			return strings.TrimSpace(msg)
		}
		if title, ok := raw["title"].(string); ok && strings.TrimSpace(title) != "" {
			return strings.TrimSpace(title)
		}
	}
	return ""
}

// NormalizeAntigravityToolUpdate normalizes agy's CommandLine/Cwd/combinedOutput/exitCode
// field variants into canonical command/cwd and stdout/exitCode JSON objects.
func NormalizeAntigravityToolUpdate(rawInput, rawOutput json.RawMessage) (json.RawMessage, json.RawMessage) {
	outIn := rawInput
	var inMap map[string]any
	if len(rawInput) > 0 && json.Unmarshal(rawInput, &inMap) == nil && inMap != nil {
		cmd := firstString(inMap, "CommandLine", "command_line", "commandLine")
		cwd := firstString(inMap, "Cwd", "WorkingDirectory", "working_dir", "workingDir", "cwd")
		if cmd != "" {
			norm := map[string]any{"command": cmd}
			if cwd != "" {
				norm["cwd"] = cwd
			}
			if b, err := json.Marshal(norm); err == nil {
				outIn = b
			}
		}
	}

	outOut := rawOutput
	var outMap map[string]any
	if len(rawOutput) > 0 && json.Unmarshal(rawOutput, &outMap) == nil && outMap != nil {
		stdout := firstString(outMap, "combinedOutput", "combined_output")
		code, hasCode := firstInt(outMap, "exitCode", "exit_code")
		if stdout != "" || hasCode {
			norm := map[string]any{}
			if stdout != "" {
				norm["stdout"] = stdout
			}
			if hasCode {
				norm["exitCode"] = code
			}
			if b, err := json.Marshal(norm); err == nil {
				outOut = b
			}
		}
	}
	return outIn, outOut
}

// IsAntigravitySessionLost reports whether an agy error or warning indicates
// a dropped or poisoned session requiring reopen/recovery.
func IsAntigravitySessionLost(msg, sessionID string) bool {
	if sessionID != "" && strings.Contains(msg, "Session not found: "+sessionID) {
		return true
	}
	return strings.Contains(msg, "Failed to rebuild agent: ") ||
		(strings.Contains(msg, "Corrupted thought signature") &&
			(strings.Contains(msg, "INVALID_ARGUMENT") || strings.Contains(msg, "400")))
}

// RawModelEntry represents one uncollapsed ACP model entry from session/new or initialize.
type RawModelEntry struct {
	ID   string
	Name string
}

// FoldAntigravityModels collapses <family>:<level> and <family>-<level> variant
// model IDs into unified catalog.ModelInfo entries with ordered effort lists.
func FoldAntigravityModels(raw []RawModelEntry) []catalog.ModelInfo {
	idSet := make(map[string]bool, len(raw))
	for _, m := range raw {
		if m.ID != "" {
			idSet[m.ID] = true
		}
	}

	counts := make(map[string]int)
	effortsByFamily := make(map[string]map[string]bool)
	for _, m := range raw {
		fam, sep, lvl, ok := parseAntigravityLevelModelID(m.ID)
		if !ok {
			continue
		}
		if sep == ':' || !idSet[fam] {
			counts[fam]++
			if effortsByFamily[fam] == nil {
				effortsByFamily[fam] = make(map[string]bool)
			}
			effortsByFamily[fam][lvl] = true
		}
	}

	var out []catalog.ModelInfo
	seen := make(map[string]bool, len(raw))
	for _, m := range raw {
		if m.ID == "" {
			continue
		}
		fam, sep, lvl, ok := parseAntigravityLevelModelID(m.ID)
		if ok && (sep == ':' || !idSet[fam]) && counts[fam] > 1 {
			if seen[fam] {
				continue
			}
			seen[fam] = true
			out = append(out, catalog.ModelInfo{
				ID:          fam,
				DisplayName: stripFamilyLabel(m.Name, sep, lvl),
				Family:      fam,
				Efforts:     orderedEfforts(effortsByFamily[fam]),
			})
			continue
		}
		if seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		var effs []string
		if counts[m.ID] > 1 {
			effs = orderedEfforts(effortsByFamily[m.ID])
		}
		out = append(out, catalog.ModelInfo{
			ID:          m.ID,
			DisplayName: m.Name,
			Family:      m.ID,
			Efforts:     effs,
		})
	}
	return out
}

func parseAntigravityLevelModelID(id string) (family string, sep byte, level string, ok bool) {
	for _, candidateSep := range []byte{':', '-'} {
		idx := strings.LastIndexByte(id, candidateSep)
		if idx <= 0 || idx >= len(id)-1 {
			continue
		}
		lvl := strings.ToLower(id[idx+1:])
		if antigravityEffortSet[lvl] {
			return id[:idx], candidateSep, lvl, true
		}
	}
	return "", 0, "", false
}

func stripFamilyLabel(name string, sep byte, lvl string) string {
	stripped := reAgyParenLabel.ReplaceAllString(name, "")
	if stripped != name {
		return strings.TrimSpace(stripped)
	}
	if sep == ':' {
		suffix := ":" + lvl
		if strings.HasSuffix(strings.ToLower(stripped), suffix) {
			return stripped[:len(stripped)-len(suffix)]
		}
	}
	return strings.TrimSpace(stripped)
}

func orderedEfforts(present map[string]bool) []string {
	var out []string
	for _, lvl := range antigravityEffortOrder {
		if present[lvl] {
			out = append(out, lvl)
		}
	}
	return out
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

func firstInt(m map[string]any, keys ...string) (int, bool) {
	for _, k := range keys {
		if v, ok := m[k].(float64); ok {
			return int(v), true
		}
	}
	return 0, false
}

func cleanTempSubdir(prefix string) (string, error) {
	dir, err := os.MkdirTemp("", prefix)
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		return real, nil
	}
	return dir, nil
}
