package claude

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/chat/adapters"
	"github.com/Rycen7822/NeoWarp/internal/chat/catalog"
	"github.com/Rycen7822/NeoWarp/internal/chat/procspawn"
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
			Value       string   `json:"value"`
			ID          string   `json:"id"`
			DisplayName string   `json:"displayName"`
			Efforts     []string `json:"efforts"`
		} `json:"models"`
	}
	if err := json.Unmarshal(rawModels, &listed); err != nil {
		return catalog.ProbeResult{}, err
	}

	defaultModel := ""
	if rawSettings, sErr := sess.ControlRequest(ctx, "get_settings", nil); sErr == nil {
		var st struct {
			Model string `json:"model"`
		}
		if json.Unmarshal(rawSettings, &st) == nil {
			defaultModel = st.Model
		}
	}

	models := make([]catalog.ModelInfo, 0, len(listed.Models))
	for _, m := range listed.Models {
		id := m.Value
		if id == "" {
			id = m.ID
		}
		if id == "" {
			continue
		}
		models = append(models, catalog.ModelInfo{
			ID:          id,
			DisplayName: m.DisplayName,
			Efforts:     m.Efforts,
		})
	}
	if len(models) == 0 {
		return catalog.ProbeResult{}, errors.New("claude: list_models returned no models")
	}
	return catalog.ProbeResult{Models: models, DefaultModel: defaultModel}, nil
}
