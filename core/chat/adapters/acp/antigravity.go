package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/core/chat/procspawn"
	"github.com/Rycen7822/NeoWarp/platform/pathguard"
)

const (
	// AntigravityMinVersion is the oldest compatible host agy ACP server release.
	AntigravityMinVersion  = "1.5.5"
	AgySkipPermissionsFlag = "--dangerously-skip-permissions"
	// AntigravityServerName is the expected agentInfo.name from agy acp initialize.
	AntigravityServerName = "Antigravity ACP Server"
)

var (
	antigravityEffortOrder = []string{"none", "off", "minimal", "low", "medium", "high", "xhigh", "max"}
	antigravityEffortSet   = map[string]bool{
		"none": true, "off": true, "minimal": true, "low": true, "medium": true,
		"high": true, "xhigh": true, "max": true,
	}
	reWinDrivePrefix         = regexp.MustCompile(`^[A-Za-z]:[\\/]`)
	reAgyParenLabel          = regexp.MustCompile(`\s*\(([^()]+)\)$`)
	defaultAntigravityHomeMu sync.Mutex

	agyKeyAliases = map[string]string{
		"Path":               "file_path",
		"AbsolutePath":       "file_path",
		"TargetFile":         "file_path",
		"Content":            "content",
		"CodeContent":        "content",
		"Url":                "url",
		"Query":              "query",
		"Pattern":            "pattern",
		"SearchDirectory":    "directory",
		"DirectoryPath":      "directory",
		"StartLine":          "start_line",
		"EndLine":            "end_line",
		"Edits":              "edits",
		"TargetContent":      "old_string",
		"ReplacementContent": "new_string",
		"ReplacementChunks":  "edits",
		"ToolSummary":        "toolSummary",
		"tool_summary":       "toolSummary",
	}
	agyEditEntryAliases = map[string]string{
		"Target":             "old_string",
		"Replacement":        "new_string",
		"TargetContent":      "old_string",
		"ReplacementContent": "new_string",
		"StartLine":          "start_line",
		"EndLine":            "end_line",
	}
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

// WithAntigravityHomeLock serializes cold spawns and probes targeting the same
// GEMINI_DIR to prevent concurrent OAuth token refresh races.
func WithAntigravityHomeLock(home string, fn func() error) error {
	key := strings.TrimSpace(home)
	if key == "" {
		key = defaultAntigravityHome()
	}
	if key == "" {
		defaultAntigravityHomeMu.Lock()
		defer defaultAntigravityHomeMu.Unlock()
		return fn()
	}
	unlock := pathguard.LockPath(key)
	defer unlock()
	return fn()
}

func defaultAntigravityHome() string {
	if env := strings.TrimSpace(os.Getenv("GEMINI_DIR")); env != "" {
		return env
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Join(home, ".gemini")
	}
	return ""
}

// AntigravitySessionStoreArgs returns --gemini-dir (and optional --app-data-dir)
// when session store isolation is configured.
func AntigravitySessionStoreArgs(geminiDir, appDataDir string) []string {
	g := strings.TrimSpace(geminiDir)
	a := strings.TrimSpace(appDataDir)
	if g == "" {
		return nil
	}
	args := []string{"--gemini-dir", g}
	if a != "" {
		args = append(args, "--app-data-dir", a)
	}
	return args
}

func IsWindowsWSLUncPath(p, goos string) bool {
	if goos != "windows" {
		return false
	}
	s := pathguard.StripWinExtendedPrefix(strings.TrimSpace(p))
	lower := strings.ToLower(strings.ReplaceAll(s, "/", `\`))
	return strings.HasPrefix(lower, `\\wsl$\`) || strings.HasPrefix(lower, `\\wsl.localhost\`)
}

// ResolveAntigravityProcessCwd keeps agy.exe's OS cwd on a local Windows drive
// for WSL UNC workspaces so Windows Credential Manager works while session/new gets UNC.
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
		stripped := pathguard.StripWinExtendedPrefix(cand)
		if !reWinDrivePrefix.MatchString(stripped) || IsWindowsWSLUncPath(stripped, goos) {
			continue
		}
		if st, err := os.Stat(stripped); err == nil && st.IsDir() {
			return stripped
		}
	}
	for _, cand := range candidates {
		stripped := pathguard.StripWinExtendedPrefix(cand)
		if reWinDrivePrefix.MatchString(stripped) && !IsWindowsWSLUncPath(stripped, goos) {
			return stripped
		}
	}
	return cwd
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

// NormalizeAntigravityToolUpdate normalizes agy's command, output, and PascalCase
// argument keys into canonical snake_case / camelCase fields consumed by NeoWarp.
func NormalizeAntigravityToolUpdate(rawInput, rawOutput json.RawMessage) (json.RawMessage, json.RawMessage) {
	outIn := rawInput
	var inMap map[string]any
	if len(rawInput) > 0 && json.Unmarshal(rawInput, &inMap) == nil && inMap != nil {
		cmd := firstString(inMap, "CommandLine", "command_line", "commandLine")
		cwd := firstString(inMap, "Cwd", "WorkingDirectory", "working_dir", "workingDir", "cwd")
		summary := firstString(inMap, "toolSummary", "tool_summary", "ToolSummary")
		if cmd != "" {
			norm := map[string]any{"command": cmd}
			if cwd != "" {
				norm["cwd"] = cwd
			}
			if summary != "" {
				norm["toolSummary"] = summary
			}
			if b, err := json.Marshal(norm); err == nil {
				outIn = b
			}
		} else if aliased, changed := aliasAntigravityInputMap(inMap); changed {
			if b, err := json.Marshal(aliased); err == nil {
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
			if errVal, ok := outMap["error"]; ok && errVal != nil {
				norm["error"] = errVal
			}
			if stderr := firstString(outMap, "stderr"); stderr != "" {
				norm["stderr"] = stderr
			}
			if outStr := firstString(outMap, "output"); outStr != "" && stdout == "" {
				norm["output"] = outStr
			}
			if b, err := json.Marshal(norm); err == nil {
				outOut = b
			}
		}
	}
	return outIn, outOut
}

func aliasAntigravityInputMap(source map[string]any) (map[string]any, bool) {
	_, hasReplacement := source["Replacement"]
	return aliasMapKeys(source, hasReplacement)
}

func hasCanonicalInputKey(source map[string]any, canonical string) bool {
	if _, ok := source[canonical]; ok {
		return true
	}
	if canonical == "file_path" {
		_, ok := source["path"]
		return ok
	}
	return false
}

func aliasMapKeys(source map[string]any, includeTopEditKeys bool) (map[string]any, bool) {
	changed := false
	out := make(map[string]any, len(source))
	for k, v := range source {
		next, ok := agyKeyAliases[k]
		if !ok && includeTopEditKeys {
			next, ok = agyEditEntryAliases[k]
		}
		if !ok || hasCanonicalInputKey(source, next) {
			if k == "edits" {
				aliased, subChanged := aliasEditList(v)
				out[k] = aliased
				if subChanged {
					changed = true
				}
				continue
			}
			out[k] = v
			continue
		}
		changed = true
		if next == "edits" {
			aliased, _ := aliasEditList(v)
			out[next] = aliased
		} else {
			out[next] = v
		}
	}
	return out, changed
}

func aliasEditList(v any) (any, bool) {
	list, ok := v.([]any)
	if !ok {
		return v, false
	}
	changed := false
	out := make([]any, len(list))
	for i, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			out[i] = item
			continue
		}
		aliased := make(map[string]any, len(m))
		for k, val := range m {
			if next, mapped := agyEditEntryAliases[k]; mapped {
				if _, exists := m[next]; !exists {
					aliased[next] = val
					changed = true
					continue
				}
			}
			aliased[k] = val
		}
		out[i] = aliased
	}
	return out, changed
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

type RawModelEntry struct {
	ID            string
	Name          string
	ContextWindow int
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

	effortsByFamily := make(map[string]map[string]string)
	sepByFamily := make(map[string]byte)
	for _, m := range raw {
		fam, sep, lvl, ok := parseAntigravityLevelModelID(m.ID)
		if !ok {
			continue
		}
		if sep == ':' || !idSet[fam] {
			if effortsByFamily[fam] == nil {
				effortsByFamily[fam] = make(map[string]string)
			}
			if _, exists := effortsByFamily[fam][lvl]; !exists || sep == ':' {
				effortsByFamily[fam][lvl] = m.ID
				if sep == ':' || sepByFamily[fam] == 0 {
					sepByFamily[fam] = sep
				}
			}
		}
	}

	var out []catalog.ModelInfo
	seen := make(map[string]bool, len(raw))
	for _, m := range raw {
		if m.ID == "" {
			continue
		}
		fam, sep, lvl, ok := parseAntigravityLevelModelID(m.ID)
		if ok && (sep == ':' || !idSet[fam]) && len(effortsByFamily[fam]) > 1 {
			if seen[fam] {
				continue
			}
			seen[fam] = true
			out = append(out, catalog.ModelInfo{
				ID:            fam,
				DisplayName:   stripFamilyLabel(m.Name, sep, lvl),
				Family:        fam,
				Efforts:       orderedEfforts(effortsByFamily[fam]),
				ContextWindow: int(adapters.EffectiveProviderContextWindow("antigravity", int64(m.ContextWindow))),
				Metadata:      buildAntigravityWireMetadata(effortsByFamily[fam], sepByFamily[fam]),
			})
			continue
		}
		if seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		var effs []string
		var meta map[string]string
		if len(effortsByFamily[m.ID]) > 1 {
			effs = orderedEfforts(effortsByFamily[m.ID])
			meta = buildAntigravityWireMetadata(effortsByFamily[m.ID], sepByFamily[m.ID])
		}
		out = append(out, catalog.ModelInfo{
			ID:            m.ID,
			DisplayName:   m.Name,
			Family:        m.ID,
			Efforts:       effs,
			ContextWindow: int(adapters.EffectiveProviderContextWindow("antigravity", int64(m.ContextWindow))),
			Metadata:      meta,
		})
	}
	return out
}

func buildAntigravityWireMetadata(wireByLevel map[string]string, sep byte) map[string]string {
	if len(wireByLevel) == 0 {
		return nil
	}
	meta := make(map[string]string, len(wireByLevel)+1)
	if sep != 0 {
		meta["effort_sep"] = string(sep)
	}
	for lvl, wireID := range wireByLevel {
		meta["effort_wire:"+lvl] = wireID
	}
	return meta
}

// ResolveAntigravityWireModelID maps a folded family ID and effort back to the
// exact advertised Antigravity ACP wire modelId (<family>:<level> or <family>-<level>).
func ResolveAntigravityWireModelID(
	model, effort string,
	rawModels []RawModelEntry,
	currentWireModel string,
) string {
	m := strings.TrimSpace(model)
	eff := strings.ToLower(strings.TrimSpace(effort))
	cur := strings.TrimSpace(currentWireModel)

	if m == "" {
		if eff == "" {
			return ""
		}
		if fam, sep, _, ok := parseAntigravityLevelModelID(cur); ok {
			if found := findAntigravityWireVariant(fam, eff, rawModels); found != "" {
				return found
			}
			if len(rawModels) == 0 && antigravityEffortSet[eff] {
				return fam + string(sep) + eff
			}
		}
		return ""
	}

	if fam, sep, _, ok := parseAntigravityLevelModelID(m); ok {
		if eff == "" {
			return m
		}
		if found := findAntigravityWireVariant(fam, eff, rawModels); found != "" {
			return found
		}
		if len(rawModels) == 0 && antigravityEffortSet[eff] {
			return fam + string(sep) + eff
		}
		if hasRawModelID(rawModels, m) {
			return m
		}
		return m
	}

	if eff != "" {
		if found := findAntigravityWireVariant(m, eff, rawModels); found != "" {
			return found
		}
		if hasRawModelID(rawModels, m) {
			return m
		}
		if len(rawModels) == 0 && antigravityEffortSet[eff] {
			if curFam, curSep, _, ok := parseAntigravityLevelModelID(cur); ok && curFam == m {
				return m + string(curSep) + eff
			}
			return m + ":" + eff
		}
		return m
	}

	if cur != "" {
		if curFam, _, _, ok := parseAntigravityLevelModelID(cur); ok && curFam == m && hasRawModelID(rawModels, cur) {
			return cur
		}
	}
	if hasRawModelID(rawModels, m) {
		return m
	}
	if fallback := firstAntigravityFamilyVariant(m, rawModels); fallback != "" {
		return fallback
	}
	return m
}

func findAntigravityWireVariant(family, effort string, rawModels []RawModelEntry) string {
	for _, sep := range []byte{':', '-'} {
		want := family + string(sep) + effort
		for _, rm := range rawModels {
			if rm.ID == want {
				return rm.ID
			}
		}
	}
	for _, rm := range rawModels {
		fam, _, lvl, ok := parseAntigravityLevelModelID(rm.ID)
		if ok && fam == family && lvl == effort {
			return rm.ID
		}
	}
	return ""
}

func firstAntigravityFamilyVariant(family string, rawModels []RawModelEntry) string {
	first := ""
	for _, rm := range rawModels {
		fam, _, lvl, ok := parseAntigravityLevelModelID(rm.ID)
		if !ok || fam != family {
			continue
		}
		if lvl == "medium" {
			return rm.ID
		}
		if first == "" {
			first = rm.ID
		}
	}
	return first
}

func hasRawModelID(rawModels []RawModelEntry, id string) bool {
	for _, rm := range rawModels {
		if rm.ID == id {
			return true
		}
	}
	return false
}

func parseAntigravityLevelModelID(id string) (family string, sep byte, level string, ok bool) {
	return catalog.SplitEffortSuffix(id)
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

func orderedEfforts(present map[string]string) []string {
	var out []string
	for _, lvl := range antigravityEffortOrder {
		if _, ok := present[lvl]; ok {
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

func cleanTempSubdir(base, prefix string) (string, error) {
	dir, err := os.MkdirTemp(base, prefix)
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		return real, nil
	}
	return dir, nil
}

var antigravityLSHTTPClient = &http.Client{Timeout: 5 * time.Second}

func resolveAntigravityLSConfig(env map[string]string, wslDistro string) (addr, csrf string, ok bool) {
	addr = lookupAgyEnv(env, "ANTIGRAVITY_LS_ADDRESS")
	csrf = lookupAgyEnv(env, "ANTIGRAVITY_CSRF_TOKEN")
	if strings.TrimSpace(wslDistro) == "" {
		if addr == "" {
			addr = strings.TrimSpace(os.Getenv("ANTIGRAVITY_LS_ADDRESS"))
		}
		if csrf == "" {
			csrf = strings.TrimSpace(os.Getenv("ANTIGRAVITY_CSRF_TOKEN"))
		}
	}
	if addr == "" || csrf == "" {
		return "", "", false
	}
	return addr, csrf, true
}

func antigravityConversationURL(addr, method string) string {
	base := strings.TrimRight(strings.TrimSpace(addr), "/")
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "http://" + base
	}
	return base + "/product.v1.ConversationService/" + method
}

// AntigravityGetConversationTitle queries ConversationService/GetConversation for title or summary.
func AntigravityGetConversationTitle(ctx context.Context, addr, csrf, conversationID string) (string, error) {
	cid := strings.TrimSpace(conversationID)
	if cid == "" {
		return "", nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	body, err := json.Marshal(map[string]any{"conversationId": cid})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(
		ctx, http.MethodPost, antigravityConversationURL(addr, "GetConversation"), bytes.NewReader(body),
	)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	req.Header.Set("x-antigravity-csrf-token", csrf)
	resp, err := antigravityLSHTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("antigravity GetConversation HTTP %d", resp.StatusCode)
	}
	return parseAntigravityConversationTitle(raw), nil
}

func parseAntigravityConversationTitle(raw []byte) string {
	type convBody struct {
		Title       string `json:"title"`
		Annotations struct {
			Title string `json:"title"`
		} `json:"annotations"`
		State struct {
			Summary string `json:"summary"`
		} `json:"state"`
	}
	var wrap struct {
		Conversation *convBody `json:"conversation"`
		convBody
	}
	if json.Unmarshal(raw, &wrap) != nil {
		return ""
	}
	pick := func(c convBody) string {
		if t := strings.TrimSpace(c.Annotations.Title); t != "" {
			return t
		}
		if t := strings.TrimSpace(c.Title); t != "" {
			return t
		}
		return strings.TrimSpace(c.State.Summary)
	}
	if wrap.Conversation != nil {
		if t := pick(*wrap.Conversation); t != "" {
			return t
		}
	}
	return pick(wrap.convBody)
}

// AntigravityUpdateConversationTitle syncs a user-edited title via ConversationService/UpdateConversation.
func AntigravityUpdateConversationTitle(ctx context.Context, addr, csrf, conversationID, title string) error {
	cid := strings.TrimSpace(conversationID)
	if cid == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	body, err := json.Marshal(map[string]any{
		"conversationId": cid,
		"annotations": map[string]any{
			"title": strings.TrimSpace(title),
		},
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(
		ctx, http.MethodPost, antigravityConversationURL(addr, "UpdateConversation"), bytes.NewReader(body),
	)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	req.Header.Set("x-antigravity-csrf-token", csrf)
	resp, err := antigravityLSHTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("antigravity UpdateConversation HTTP %d", resp.StatusCode)
	}
	return nil
}

// SyncAntigravityTitleIfConfigured syncs a title to the Antigravity LS when env credentials are available.
func SyncAntigravityTitleIfConfigured(
	ctx context.Context,
	env map[string]string,
	wslDistro, conversationID, title string,
) error {
	addr, csrf, ok := resolveAntigravityLSConfig(env, wslDistro)
	if !ok {
		return adapters.ErrTitleSyncUnsupported
	}
	return AntigravityUpdateConversationTitle(ctx, addr, csrf, conversationID, title)
}
