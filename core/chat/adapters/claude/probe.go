package claude

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/core/chat/procspawn"
)

func ProbeArgs() []string {
	return []string{
		"-p",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
	}
}

// ProbeModels launches one-shot Claude stream-json and queries initialize +
// list_models + get_settings before closing stdin.
func (a *Adapter) ProbeModels(ctx context.Context, scope catalog.Scope) (catalog.ProbeResult, error) {
	cmdName := adapters.ResolveCommand(a.Command, "claude")
	cfg := adapters.SessionConfig{AccountHome: strings.TrimSpace(scope.AccountKey)}
	envOverlay, envToDelete := buildEnvOverlay(cfg)

	piped, err := procspawn.StartPiped(ctx, procspawn.LaunchSpec{
		Program:     cmdName,
		Args:        ProbeArgs(),
		WSLDistro:   strings.TrimSpace(scope.WSLDistro),
		EnvOverlay:  envOverlay,
		EnvToDelete: envToDelete,
	})
	if err != nil {
		return catalog.ProbeResult{}, err
	}
	defer func() { _ = piped.Close() }()

	return ProbeWithStream(ctx, piped.Stdout, piped.Stdin)
}

func ProbeWithStream(ctx context.Context, r io.Reader, w io.WriteCloser) (catalog.ProbeResult, error) {
	sess, err := OpenWithStream(ctx, r, w, nil, adapters.SessionConfig{})
	if err != nil {
		return catalog.ProbeResult{}, err
	}
	defer func() { _ = sess.Close(ctx) }()

	rawModels, err := sess.ControlRequest(ctx, "list_models", nil)
	if err != nil {
		return catalog.ProbeResult{}, err
	}
	var listed struct {
		Models []struct {
			Value                 string   `json:"value"`
			ID                    string   `json:"id"`
			DisplayName           string   `json:"displayName"`
			SupportsEffort        *bool    `json:"supportsEffort"`
			SupportedEffortLevels []string `json:"supportedEffortLevels"`
			Efforts               []string `json:"efforts"`
			SupportsFastMode      bool     `json:"supportsFastMode"`
			ContextWindow         int      `json:"contextWindow"`
			MaxContextTokens      int      `json:"maxContextTokens"`
			Disabled              bool     `json:"disabled"`
		} `json:"models"`
	}
	if err := json.Unmarshal(rawModels, &listed); err != nil {
		return catalog.ProbeResult{}, err
	}

	defaultModel := ""
	defaultEffort := ""
	if rawSettings, sErr := sess.ControlRequest(ctx, "get_settings", nil); sErr == nil {
		var st struct {
			Model       string `json:"model"`
			EffortLevel string `json:"effortLevel"`
		}
		if json.Unmarshal(rawSettings, &st) == nil {
			defaultModel = strings.TrimSpace(st.Model)
			defaultEffort = strings.TrimSpace(st.EffortLevel)
		}
	}

	models := make([]catalog.ModelInfo, 0, len(listed.Models))
	for _, m := range listed.Models {
		if m.Disabled {
			continue
		}
		id := strings.TrimSpace(m.Value)
		if id == "" {
			id = strings.TrimSpace(m.ID)
		}
		if id == "" {
			continue
		}
		efforts := resolveClaudeModelEfforts(m.SupportsEffort, m.SupportedEffortLevels, m.Efforts)
		defEffort := ""
		if id == defaultModel && defaultEffort != "" && slices.Contains(efforts, defaultEffort) {
			defEffort = defaultEffort
		}
		ctxWin := m.ContextWindow
		if ctxWin <= 0 {
			ctxWin = m.MaxContextTokens
		}
		if ctxWin <= 0 {
			ctxWin = int(claudeContextWindowHint(id))
		}
		models = append(models, catalog.ModelInfo{
			ID:            id,
			DisplayName:   m.DisplayName,
			Efforts:       efforts,
			DefaultEffort: defEffort,
			SupportsFast:  m.SupportsFastMode,
			ContextWindow: ctxWin,
		})
	}
	if len(models) == 0 {
		return catalog.ProbeResult{}, errors.New("claude: list_models returned no models")
	}
	return catalog.ProbeResult{Models: models, DefaultModel: defaultModel}, nil
}

func resolveClaudeModelEfforts(supportsEffort *bool, supported, legacy []string) []string {
	if supportsEffort != nil && !*supportsEffort {
		return nil
	}
	raw := supported
	if len(raw) == 0 {
		raw = legacy
	}
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		lvl := strings.TrimSpace(item)
		if lvl != "" && !slices.Contains(out, lvl) {
			out = append(out, lvl)
		}
	}
	return out
}
