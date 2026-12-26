package codex

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/core/chat/procspawn"
)

const modelsCacheTTL = 5 * time.Minute

// ModelsCacheStat captures stat metadata of CODEX_HOME/models_cache.json for
// offline bundled-fallback detection.
type ModelsCacheStat struct {
	ModTime time.Time
	Size    int64
}

func ReadModelsCacheStat(home string) *ModelsCacheStat {
	if strings.TrimSpace(home) == "" {
		return nil
	}
	info, err := os.Stat(filepath.Join(home, "models_cache.json"))
	if err != nil || info.IsDir() {
		return nil
	}
	return &ModelsCacheStat{ModTime: info.ModTime(), Size: info.Size()}
}

func ClassifyAccountRead(resp map[string]any) string {
	if resp == nil {
		return "unknown"
	}
	if _, hasAccount := resp["account"]; !hasAccount {
		return "unknown"
	}
	reqAuth, hasReqAuth := resp["requiresOpenaiAuth"].(bool)
	if hasReqAuth && !reqAuth {
		return "custom"
	}
	acc := resp["account"]
	if acc == nil {
		if hasReqAuth && reqAuth {
			return "notSignedIn"
		}
		return "unknown"
	}
	if m, ok := acc.(map[string]any); ok {
		if t, ok := m["type"].(string); ok && (t == "apiKey" || t == "chatgpt") {
			return t
		}
	}
	return "unknown"
}

// IsOfflineBundledFallback detects whether Codex returned a stale bundled
// fallback list instead of refreshing CODEX_HOME/models_cache.json.
func IsOfflineBundledFallback(accountKind string, usesLocalCatalog bool, before, after *ModelsCacheStat, now time.Time) bool {
	if usesLocalCatalog || accountKind == "apiKey" || accountKind == "custom" || accountKind == "notSignedIn" {
		return false
	}
	if accountKind == "unknown" && before == nil {
		return false
	}
	if after == nil {
		return true
	}
	updated := before == nil || !after.ModTime.Equal(before.ModTime) || after.Size != before.Size
	return !updated && now.Sub(after.ModTime) > modelsCacheTTL
}

func ProbeArgs() []string {
	return []string{
		"-c", "project_root_markers=[]",
		"-c", "approval_policy=never",
		"-c", "features.plugins=false",
		"app-server",
	}
}

func (a *Adapter) ProbeModels(ctx context.Context, scope catalog.Scope) (catalog.ProbeResult, error) {
	cmdName := adapters.ResolveCommand(a.Command, "codex")
	wslDistro := strings.TrimSpace(scope.WSLDistro)
	home := strings.TrimSpace(scope.AccountKey)
	cacheHome := ""
	var before *ModelsCacheStat
	if wslDistro == "" {
		cacheHome = home
		if cacheHome == "" {
			cacheHome = defaultCodexHome()
		}
		before = ReadModelsCacheStat(cacheHome)
	}

	env := map[string]string{}
	if home != "" {
		env["CODEX_HOME"] = home
	}
	var piped *procspawn.PipedProcess
	err := WithCodexHomeLock(cacheHome, func() error {
		var serr error
		piped, serr = procspawn.StartPiped(ctx, procspawn.LaunchSpec{
			Program:    cmdName,
			Args:       ProbeArgs(),
			WSLDistro:  wslDistro,
			EnvOverlay: env,
		})
		return serr
	})
	if err != nil {
		return catalog.ProbeResult{}, err
	}
	defer func() { _ = piped.Close() }()

	peer := jsonlrpc.NewPeer(piped.Stdout, piped.Stdin, jsonlrpc.StreamCloser(piped.Stdout, piped.Stdin), jsonlrpc.Config{
		OmitJSONRPCVersion: true,
	})
	defer func() { _ = peer.Close() }()

	res, err := ProbeWithPeer(ctx, peer, cacheHome, before, time.Now())
	if err == nil && wslDistro != "" {
		res.OfflineFallback = false
	}
	return res, err
}

func defaultCodexHome() string {
	if envHome := strings.TrimSpace(os.Getenv("CODEX_HOME")); envHome != "" {
		return envHome
	}
	if homeDir, err := os.UserHomeDir(); err == nil && homeDir != "" {
		return filepath.Join(homeDir, ".codex")
	}
	return ""
}

func ProbeWithPeer(
	ctx context.Context,
	peer *jsonlrpc.Peer,
	accountHome string,
	cacheBefore *ModelsCacheStat,
	now time.Time,
) (catalog.ProbeResult, error) {
	if _, err := Initialize(ctx, peer); err != nil {
		return catalog.ProbeResult{}, err
	}

	var accResp map[string]any
	accountKind := "unknown"
	if err := peer.Call(ctx, "account/read", map[string]any{"refreshToken": false}, &accResp); err == nil {
		accountKind = ClassifyAccountRead(accResp)
	}

	usesLocalCatalog := false
	cfgCtx, cfgCancel := context.WithTimeout(ctx, 3*time.Second)
	var cfgResp struct {
		Config map[string]any `json:"config"`
	}
	if err := peer.Call(cfgCtx, "config/read", map[string]any{}, &cfgResp); err == nil && cfgResp.Config != nil {
		if v, ok := cfgResp.Config["model_catalog_json"].(string); ok && strings.TrimSpace(v) != "" {
			usesLocalCatalog = true
		}
	}
	cfgCancel()

	var models []catalog.ModelInfo
	defaultModel := ""
	cursor := ""
	for page := 0; page < 16; page++ {
		params := map[string]any{"limit": 100}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var pageResp struct {
			Data []struct {
				ID                        string `json:"id"`
				Model                     string `json:"model"`
				DisplayName               string `json:"displayName"`
				IsDefault                 bool   `json:"isDefault"`
				DefaultReasoningEffort    string `json:"defaultReasoningEffort"`
				ContextWindow             int    `json:"contextWindow"`
				ModelContextWindow        int    `json:"modelContextWindow"`
				SupportedReasoningEfforts []struct {
					ReasoningEffort string `json:"reasoningEffort"`
				} `json:"supportedReasoningEfforts"`
			} `json:"data"`
			NextCursor string `json:"nextCursor"`
		}
		if err := peer.Call(ctx, "model/list", params, &pageResp); err != nil {
			if accountKind == "notSignedIn" {
				return catalog.ProbeResult{UnavailableReason: "notSignedIn"}, catalog.ErrProbeUnavailable
			}
			return catalog.ProbeResult{}, err
		}
		for _, item := range pageResp.Data {
			id := item.Model
			if id == "" {
				id = item.ID
			}
			if id == "" {
				continue
			}
			efforts := make([]string, 0, len(item.SupportedReasoningEfforts))
			for _, e := range item.SupportedReasoningEfforts {
				if e.ReasoningEffort != "" {
					efforts = append(efforts, e.ReasoningEffort)
				}
			}
			ctxWin := item.ContextWindow
			if ctxWin <= 0 {
				ctxWin = item.ModelContextWindow
			}
			models = append(models, catalog.ModelInfo{
				ID:            id,
				DisplayName:   item.DisplayName,
				Efforts:       efforts,
				DefaultEffort: item.DefaultReasoningEffort,
				ContextWindow: ctxWin,
			})
			if item.IsDefault && defaultModel == "" {
				defaultModel = id
			}
		}
		if pageResp.NextCursor == "" || pageResp.NextCursor == cursor {
			break
		}
		cursor = pageResp.NextCursor
	}
	if len(models) == 0 {
		if accountKind == "notSignedIn" {
			return catalog.ProbeResult{UnavailableReason: "notSignedIn"}, catalog.ErrProbeUnavailable
		}
		return catalog.ProbeResult{}, errors.New("codex: model/list returned no models")
	}

	after := ReadModelsCacheStat(accountHome)
	offline := IsOfflineBundledFallback(accountKind, usesLocalCatalog, cacheBefore, after, now)
	return catalog.ProbeResult{
		Models:          models,
		DefaultModel:    defaultModel,
		OfflineFallback: offline,
	}, nil
}

// ProbeCommands queries Codex app-server skills/list for scope.CWD.
func (a *Adapter) ProbeCommands(ctx context.Context, scope adapters.CommandScope) ([]adapters.SlashCommand, error) {
	cmdName := adapters.ResolveCommand(a.Command, "codex")
	wslDistro := strings.TrimSpace(scope.WSLDistro)
	home := strings.TrimSpace(scope.AccountKey)
	cacheHome := ""
	if wslDistro == "" {
		cacheHome = home
		if cacheHome == "" {
			cacheHome = defaultCodexHome()
		}
	}
	env := map[string]string{}
	if home != "" {
		env["CODEX_HOME"] = home
	}
	var piped *procspawn.PipedProcess
	err := WithCodexHomeLock(cacheHome, func() error {
		var serr error
		piped, serr = procspawn.StartPiped(ctx, procspawn.LaunchSpec{
			Program:    cmdName,
			Args:       ProbeArgs(),
			Dir:        strings.TrimSpace(scope.CWD),
			WSLDistro:  wslDistro,
			EnvOverlay: env,
		})
		return serr
	})
	if err != nil {
		return nil, err
	}
	defer func() { _ = piped.Close() }()

	peer := jsonlrpc.NewPeer(piped.Stdout, piped.Stdin, jsonlrpc.StreamCloser(piped.Stdout, piped.Stdin), jsonlrpc.Config{
		OmitJSONRPCVersion: true,
	})
	defer func() { _ = peer.Close() }()
	if _, err := Initialize(ctx, peer); err != nil {
		return nil, err
	}
	return listCodexSkills(ctx, peer, scope.CWD)
}

type codexSkillRef struct {
	Name string
	Path string
}

func listCodexSkills(ctx context.Context, peer *jsonlrpc.Peer, cwd string) ([]adapters.SlashCommand, error) {
	cmds, _, err := listCodexSkillsWithPaths(ctx, peer, cwd)
	return cmds, err
}

func listCodexSkillsWithPaths(
	ctx context.Context,
	peer *jsonlrpc.Peer,
	cwd string,
) ([]adapters.SlashCommand, map[string]codexSkillRef, error) {
	params := map[string]any{}
	if clean := strings.TrimSpace(cwd); clean != "" {
		params["cwds"] = []string{clean}
	}
	var resp struct {
		Data []struct {
			Skills []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Path        string `json:"path"`
				Enabled     *bool  `json:"enabled"`
			} `json:"skills"`
		} `json:"data"`
		Skills []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Path        string `json:"path"`
			Enabled     *bool  `json:"enabled"`
		} `json:"skills"`
	}
	if err := peer.Call(ctx, "skills/list", params, &resp); err != nil {
		return nil, nil, err
	}
	seen := make(map[string]bool)
	refs := make(map[string]codexSkillRef)
	var out []adapters.SlashCommand
	appendSkill := func(name, desc, path string, enabled *bool) {
		if enabled != nil && !*enabled {
			return
		}
		clean := strings.TrimPrefix(strings.TrimSpace(name), "/")
		clean = strings.TrimPrefix(clean, "$")
		if clean == "" {
			return
		}
		key := strings.ToLower(clean)
		if seen[key] {
			return
		}
		seen[key] = true
		if p := strings.TrimSpace(path); p != "" {
			refs[key] = codexSkillRef{Name: clean, Path: p}
		}
		out = append(out, adapters.SlashCommand{
			Name:        clean,
			Description: strings.TrimSpace(desc),
			Source:      "skill",
		})
	}
	for _, entry := range resp.Data {
		for _, sk := range entry.Skills {
			appendSkill(sk.Name, sk.Description, sk.Path, sk.Enabled)
		}
	}
	for _, sk := range resp.Skills {
		appendSkill(sk.Name, sk.Description, sk.Path, sk.Enabled)
	}
	return out, refs, nil
}
