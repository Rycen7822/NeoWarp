package acp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"runtime"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/chat/adapters"
	"github.com/Rycen7822/NeoWarp/internal/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/internal/chat/catalog"
	"github.com/Rycen7822/NeoWarp/internal/chat/procspawn"
)

// ProbeModels launches a short-lived ACP server in a private temp directory,
// discovers available models via session/new (cleaning up via session/delete),
// and folds Antigravity effort variants when probing agy.
func (a *Adapter) ProbeModels(ctx context.Context, scope catalog.Scope) (catalog.ProbeResult, error) {
	spec, err := a.Spec()
	if err != nil {
		return catalog.ProbeResult{}, err
	}
	if spec.ModelDiscovery == ModelDiscoveryUnavailable {
		return catalog.ProbeResult{UnavailableReason: "unsupported"}, catalog.ErrProbeUnavailable
	}

	probeCtx := ctx
	var cancel context.CancelFunc
	if spec.Agent == "antigravity" {
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			probeCtx, cancel = context.WithTimeout(ctx, AntigravityProbeTimeout(runtime.GOOS))
			defer cancel()
		}
	}

	tempDir, err := cleanTempSubdir("neowarp-acp-probe-*")
	if err != nil {
		return catalog.ProbeResult{}, err
	}
	defer func() { _ = os.RemoveAll(tempDir) }()

	cfg := adapters.SessionConfig{
		CWD:            tempDir,
		PermissionMode: adapters.PermissionAsk,
		AccountHome:    strings.TrimSpace(scope.AccountKey),
	}
	env := make(map[string]string, len(spec.Env))
	for k, v := range spec.Env {
		env[k] = v
	}
	args := BuildLaunchArgs(spec, cfg)

	piped, err := procspawn.StartPiped(probeCtx, procspawn.LaunchSpec{
		Program:    spec.Command,
		Args:       args,
		Dir:        tempDir,
		EnvOverlay: env,
	})
	if err != nil {
		return catalog.ProbeResult{}, err
	}
	defer func() { _ = piped.Close() }()

	var peer *jsonlrpc.Peer
	peer = jsonlrpc.NewPeer(piped.Stdout, piped.Stdin, multiCloser{piped.Stdin, piped.Stdout}, jsonlrpc.Config{
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, _ json.RawMessage) (any, *jsonlrpc.RPCError) {
			return nil, &jsonlrpc.RPCError{Code: CodeMethodNotFound, Message: "probe rejects " + method}
		},
		OnCallTimeout: func(id int64, _ string) {
			if peer != nil {
				_ = peer.Notify("$/cancel_request", map[string]any{"requestId": id})
			}
		},
	})
	defer func() { _ = peer.Close() }()

	return ProbeWithPeer(probeCtx, peer, spec, tempDir)
}

// ProbeWithPeer runs ACP model discovery against an already-open peer.
func ProbeWithPeer(ctx context.Context, peer *jsonlrpc.Peer, spec LaunchSpec, cwd string) (catalog.ProbeResult, error) {
	initResp, err := Initialize(ctx, peer, spec)
	if err != nil {
		if errors.Is(err, ErrAuthRequired) {
			return catalog.ProbeResult{UnavailableReason: "signedOut"}, catalog.ErrProbeUnavailable
		}
		return catalog.ProbeResult{}, err
	}
	if spec.ModelDiscovery == ModelDiscoveryInitialize {
		rawModels, defModel := extractACPModels(initResp)
		return finalizeACPProbeResult(spec, rawModels, defModel)
	}

	var sessResp map[string]any
	err = peer.Call(ctx, "session/new", map[string]any{
		"cwd":        cwd,
		"mcpServers": []any{},
	}, &sessResp)
	if err != nil {
		classified := classifyACPError(err)
		if errors.Is(classified, ErrAuthRequired) {
			return catalog.ProbeResult{UnavailableReason: "signedOut"}, catalog.ErrProbeUnavailable
		}
		return catalog.ProbeResult{}, classified
	}
	if sid, _ := sessResp["sessionId"].(string); sid != "" {
		_ = peer.Call(ctx, "session/delete", map[string]any{"sessionId": sid}, nil)
	}
	rawModels, defModel := extractACPModels(sessResp)
	return finalizeACPProbeResult(spec, rawModels, defModel)
}

func finalizeACPProbeResult(spec LaunchSpec, raw []RawModelEntry, defaultModel string) (catalog.ProbeResult, error) {
	if len(raw) == 0 {
		return catalog.ProbeResult{}, errors.New("acp: server returned no models")
	}
	if spec.Agent == "antigravity" {
		models := FoldAntigravityModels(raw)
		if fam, _, _, ok := parseAntigravityLevelModelID(defaultModel); ok {
			for _, m := range models {
				if m.ID == fam {
					defaultModel = fam
					break
				}
			}
		}
		return catalog.ProbeResult{Models: models, DefaultModel: defaultModel}, nil
	}
	models := make([]catalog.ModelInfo, 0, len(raw))
	for _, m := range raw {
		models = append(models, catalog.ModelInfo{ID: m.ID, DisplayName: m.Name})
	}
	return catalog.ProbeResult{Models: models, DefaultModel: defaultModel}, nil
}

func extractACPModels(resp map[string]any) ([]RawModelEntry, string) {
	var raw []RawModelEntry
	defaultModel := ""
	if modelsObj, ok := resp["models"].(map[string]any); ok {
		if cur, ok := modelsObj["currentModelId"].(string); ok {
			defaultModel = cur
		}
		if list, ok := modelsObj["availableModels"].([]any); ok {
			for _, item := range list {
				m, ok := item.(map[string]any)
				if !ok {
					continue
				}
				id, _ := m["modelId"].(string)
				if id == "" {
					id, _ = m["id"].(string)
				}
				name, _ := m["name"].(string)
				if id != "" {
					raw = append(raw, RawModelEntry{ID: id, Name: name})
				}
			}
		}
	}
	if len(raw) == 0 {
		if opts, ok := resp["configOptions"].([]any); ok {
			for _, item := range opts {
				m, ok := item.(map[string]any)
				if !ok || m["id"] != "model" {
					continue
				}
				if cur, ok := m["currentValue"].(string); ok && defaultModel == "" {
					defaultModel = cur
				}
				if list, ok := m["options"].([]any); ok {
					for _, optItem := range list {
						o, ok := optItem.(map[string]any)
						if !ok {
							continue
						}
						id, _ := o["value"].(string)
						name, _ := o["name"].(string)
						if id != "" {
							raw = append(raw, RawModelEntry{ID: id, Name: name})
						}
					}
				}
			}
		}
	}
	return raw, defaultModel
}
