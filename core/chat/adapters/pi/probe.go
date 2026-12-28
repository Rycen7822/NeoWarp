package pi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/core/chat/procspawn"
)

// ProbeArgs constructs sessionless Pi RPC probe arguments, disabling tools and
// MCP automatically when cliVersion >= 1.0.4.
func ProbeArgs(cliVersion string) []string {
	args := []string{"--mode", "rpc"}
	if cliVersion != "" && adapters.CompareVersions(cliVersion, MinLimitedToolsVersion) >= 0 {
		args = append(args, "--no-tools", "--no-mcp")
	}
	args = append(args, "--no-session")
	return args
}

// ProbeModels launches a sessionless Pi RPC process, auto-cancels any extension
// UI dialogs, and queries get_state + get_available_models.
func (a *Adapter) ProbeModels(ctx context.Context, scope catalog.Scope) (catalog.ProbeResult, error) {
	cmdName := adapters.ResolveCommand(a.Command, "pi")
	wslDistro := strings.TrimSpace(scope.WSLDistro)
	ver := probeCLIVersion(ctx, cmdName, wslDistro)
	env := map[string]string{}
	if strings.TrimSpace(scope.AccountKey) != "" {
		env["PI_CODING_AGENT_DIR"] = strings.TrimSpace(scope.AccountKey)
	}

	piped, err := procspawn.StartPiped(ctx, procspawn.LaunchSpec{
		Program:    cmdName,
		Args:       ProbeArgs(ver),
		WSLDistro:  wslDistro,
		EnvOverlay: env,
	})
	if err != nil {
		return catalog.ProbeResult{}, err
	}
	defer func() { _ = piped.Close() }()

	res, err := ProbeWithStream(ctx, piped.Stdout, piped.Stdin)
	if err != nil {
		return catalog.ProbeResult{}, err
	}
	if patterns := readPiEnabledModels(ctx, scope); len(patterns) > 0 {
		res.Models = applyEnabledModels(res.Models, patterns)
	}
	return res, nil
}

// ProbeCommands launches a sessionless Pi RPC process in scope.CWD to read
// project-aware extension, prompt template, and skill commands via get_commands.
func (a *Adapter) ProbeCommands(ctx context.Context, scope adapters.CommandScope) ([]adapters.SlashCommand, error) {
	cmdName := adapters.ResolveCommand(a.Command, "pi")
	wslDistro := strings.TrimSpace(scope.WSLDistro)
	env := map[string]string{}
	if strings.TrimSpace(scope.AccountKey) != "" {
		env["PI_CODING_AGENT_DIR"] = strings.TrimSpace(scope.AccountKey)
	}
	piped, err := procspawn.StartPiped(ctx, procspawn.LaunchSpec{
		Program:    cmdName,
		Args:       []string{"--mode", "rpc", "--no-session"},
		Dir:        strings.TrimSpace(scope.CWD),
		WSLDistro:  wslDistro,
		EnvOverlay: env,
	})
	if err != nil {
		return nil, err
	}
	defer func() { _ = piped.Close() }()
	return ProbeCommandsWithStream(ctx, piped.Stdout, piped.Stdin)
}

func ProbeCommandsWithStream(ctx context.Context, r io.Reader, w io.WriteCloser) ([]adapters.SlashCommand, error) {
	sess := &Session{pending: jsonlrpc.NewPendingTable[piResponse]()}
	sess.peer = jsonlrpc.NewPeerPaused(r, w, jsonlrpc.StreamCloser(r, w), jsonlrpc.Config{
		OnRawLine: sess.handleRawLine,
		OnClose:   sess.onPeerClose,
	})
	sess.peer.Start()
	defer func() {
		sess.loss.MarkClosing()
		_ = sess.peer.Close()
	}()
	return sess.ListCommands(ctx)
}

func readPiEnabledModels(ctx context.Context, scope catalog.Scope) []string {
	var raw []byte
	wslDistro := strings.TrimSpace(scope.WSLDistro)
	if wslDistro != "" {
		rCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		env := map[string]string{}
		if dir := strings.TrimSpace(scope.AccountKey); dir != "" {
			env["PI_CODING_AGENT_DIR"] = dir
		}
		var out bytes.Buffer
		jp, err := procspawn.Start(rCtx, procspawn.LaunchSpec{
			Program:    "sh",
			Args:       []string{"-c", `cat "${PI_CODING_AGENT_DIR:-$HOME/.pi/agent}/settings.json" 2>/dev/null || true`},
			WSLDistro:  wslDistro,
			EnvOverlay: env,
			Stdout:     &out,
		})
		if err != nil {
			return nil
		}
		_ = jp.Wait()
		_ = jp.Close()
		raw = out.Bytes()
	} else {
		agentDir := strings.TrimSpace(scope.AccountKey)
		if agentDir == "" {
			agentDir = strings.TrimSpace(os.Getenv("PI_CODING_AGENT_DIR"))
		}
		if agentDir == "" {
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				agentDir = filepath.Join(home, ".pi", "agent")
			}
		}
		if agentDir == "" {
			return nil
		}
		data, err := os.ReadFile(filepath.Join(agentDir, "settings.json"))
		if err != nil {
			return nil
		}
		raw = data
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var doc struct {
		EnabledModels []string `json:"enabledModels"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	return doc.EnabledModels
}

func applyEnabledModels(models []catalog.ModelInfo, patterns []string) []catalog.ModelInfo {
	if len(models) == 0 || len(patterns) == 0 {
		return models
	}
	matched := make([]bool, len(models))
	preferred := make([]catalog.ModelInfo, 0, len(patterns))
	for _, rawPat := range patterns {
		pat, suffixLevel := splitPiEnabledPattern(rawPat)
		if pat == "" {
			continue
		}
		for i, m := range models {
			if matched[i] || !matchPiEnabledPattern(pat, m.ID) {
				continue
			}
			matched[i] = true
			cp := m
			cp.Preferred = true
			if cp.DefaultEffort == "" && suffixLevel != "" && slices.Contains(cp.Efforts, suffixLevel) {
				cp.DefaultEffort = suffixLevel
			}
			preferred = append(preferred, cp)
		}
	}
	if len(preferred) == 0 {
		return models
	}
	out := make([]catalog.ModelInfo, 0, len(models))
	out = append(out, preferred...)
	for i, m := range models {
		if !matched[i] {
			cp := m
			cp.Preferred = false
			out = append(out, cp)
		}
	}
	return out
}

func splitPiEnabledPattern(raw string) (pattern, thinkingLevel string) {
	pat := strings.TrimSpace(raw)
	if pat == "" {
		return "", ""
	}
	if idx := strings.LastIndexByte(pat, ':'); idx > 0 && idx < len(pat)-1 {
		lvl := strings.ToLower(strings.TrimSpace(pat[idx+1:]))
		if slices.Contains(piThinkingLevels, lvl) {
			return strings.TrimSpace(pat[:idx]), lvl
		}
	}
	return pat, ""
}

func matchPiEnabledPattern(pattern, fullID string) bool {
	pat := strings.ToLower(strings.TrimSpace(pattern))
	id := strings.ToLower(strings.TrimSpace(fullID))
	if pat == "" || id == "" {
		return false
	}
	shortID := id
	if _, after, ok := strings.Cut(id, "/"); ok && after != "" {
		shortID = after
	}
	if id == pat || (!strings.ContainsRune(pat, '/') && shortID == pat) {
		return true
	}
	if strings.ContainsAny(pat, "*?") {
		return matchWildcardFold(pat, id) || (!strings.ContainsRune(pat, '/') && matchWildcardFold(pat, shortID))
	}
	return false
}

func matchWildcardFold(pattern, text string) bool {
	pi, ti := 0, 0
	starIdx, matchIdx := -1, 0
	for ti < len(text) {
		if pi < len(pattern) && (pattern[pi] == '?' || pattern[pi] == text[ti]) {
			pi++
			ti++
		} else if pi < len(pattern) && pattern[pi] == '*' {
			starIdx = pi
			matchIdx = ti
			pi++
		} else if starIdx != -1 {
			pi = starIdx + 1
			matchIdx++
			ti = matchIdx
		} else {
			return false
		}
	}
	for pi < len(pattern) && pattern[pi] == '*' {
		pi++
	}
	return pi == len(pattern)
}

var piThinkingLevels = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

func supportedThinkingLevels(reasoning bool, levelMap map[string]*string) []string {
	if !reasoning {
		return nil
	}
	out := make([]string, 0, len(piThinkingLevels))
	for _, lvl := range piThinkingLevels {
		mapped, present := levelMap[lvl]
		if present && mapped == nil {
			continue
		}
		if (lvl == "xhigh" || lvl == "max") && (!present || mapped == nil) {
			continue
		}
		out = append(out, lvl)
	}
	return out
}

func ProbeWithStream(ctx context.Context, r io.Reader, w io.WriteCloser) (catalog.ProbeResult, error) {
	sess := &Session{pending: jsonlrpc.NewPendingTable[piResponse]()}
	sess.peer = jsonlrpc.NewPeerPaused(r, w, jsonlrpc.StreamCloser(r, w), jsonlrpc.Config{
		OnRawLine: sess.handleRawLine,
		OnClose:   sess.onPeerClose,
	})
	sess.peer.Start()
	defer func() {
		sess.loss.MarkClosing()
		_ = sess.peer.Close()
	}()

	st, err := sess.GetState(ctx)
	if err != nil {
		return catalog.ProbeResult{}, err
	}
	var avail struct {
		Models []struct {
			ID               string             `json:"id"`
			Name             string             `json:"name"`
			Provider         string             `json:"provider"`
			Reasoning        bool               `json:"reasoning"`
			ThinkingLevelMap map[string]*string `json:"thinkingLevelMap"`
			ContextWindow    int                `json:"contextWindow"`
		} `json:"models"`
	}
	if err := sess.Command(ctx, "get_available_models", nil, &avail); err != nil {
		return catalog.ProbeResult{}, err
	}
	defaultModel := st.Model.ID
	if st.Model.Provider != "" && defaultModel != "" && !strings.Contains(defaultModel, "/") {
		defaultModel = st.Model.Provider + "/" + defaultModel
	}
	curThinking := strings.TrimSpace(st.ThinkingLevel)
	models := make([]catalog.ModelInfo, 0, len(avail.Models))
	for _, m := range avail.Models {
		if m.ID == "" {
			continue
		}
		id := m.ID
		if m.Provider != "" && !strings.Contains(id, "/") {
			id = m.Provider + "/" + id
		}
		efforts := supportedThinkingLevels(m.Reasoning, m.ThinkingLevelMap)
		defEffort := ""
		if id == defaultModel && curThinking != "" && slices.Contains(efforts, curThinking) {
			defEffort = curThinking
		}
		models = append(models, catalog.ModelInfo{
			ID:            id,
			DisplayName:   m.Name,
			Efforts:       efforts,
			DefaultEffort: defEffort,
			ContextWindow: m.ContextWindow,
		})
	}
	if len(models) == 0 {
		return catalog.ProbeResult{}, errors.New("pi: get_available_models returned no models")
	}
	return catalog.ProbeResult{
		Models:       models,
		DefaultModel: defaultModel,
	}, nil
}

func probeCLIVersion(ctx context.Context, cmdName, wslDistro string) string {
	return adapters.CachedCLIVersion(cmdName, wslDistro, func() string {
		vCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var out bytes.Buffer
		jp, err := procspawn.Start(vCtx, procspawn.LaunchSpec{
			Program:   cmdName,
			Args:      []string{"--version"},
			WSLDistro: wslDistro,
			Stdout:    &out,
		})
		if err != nil {
			return ""
		}
		_ = jp.Wait()
		_ = jp.Close()
		return adapters.ExtractVersion(out.String())
	})
}
