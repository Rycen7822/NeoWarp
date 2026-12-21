package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/adapters"
	"github.com/Rycen7822/NeoWarp/internal/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/internal/chat/catalog"
	"github.com/Rycen7822/NeoWarp/internal/chat/procspawn"
)

var (
	reANSIEscape        = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)
	reParenModelListing = regexp.MustCompile(`^(.*\S)\s+\(([^()\s]+)\)$`)
	reHeaderRuleLine    = regexp.MustCompile(`^-+$`)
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
		reason := strings.TrimSpace(spec.ModelUnavailableReason)
		if reason == "" {
			reason = "unsupported"
		}
		return catalog.ProbeResult{UnavailableReason: reason}, catalog.ErrProbeUnavailable
	}
	if spec.ModelDiscovery == ModelDiscoveryCommand && len(spec.ModelListingArgs) > 0 {
		res, cerr := probeModelsByCommand(ctx, spec, scope)
		if cerr == nil && len(res.Models) > 0 {
			return res, nil
		}
		if spec.Agent != "opencode" {
			return catalog.ProbeResult{}, cerr
		}
	}

	probeCtx := ctx
	var cancel context.CancelFunc
	if spec.Agent == "antigravity" {
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			probeCtx, cancel = context.WithTimeout(ctx, AntigravityProbeTimeout(runtime.GOOS))
			defer cancel()
		}
	}

	wslDistro := strings.TrimSpace(scope.WSLDistro)
	probeDir := "/tmp"
	if wslDistro == "" {
		tempDir, err := cleanTempSubdir("", "neowarp-acp-probe-*")
		if err != nil {
			return catalog.ProbeResult{}, err
		}
		defer func() { _ = os.RemoveAll(tempDir) }()
		probeDir = tempDir
	}

	cfg := adapters.SessionConfig{
		CWD:            probeDir,
		WSLDistro:      wslDistro,
		PermissionMode: adapters.PermissionAsk,
		AccountHome:    strings.TrimSpace(scope.AccountKey),
	}
	env, envToDelete := BuildLaunchEnv(spec, cfg)
	args := BuildLaunchArgs(spec, cfg)

	piped, err := procspawn.StartPiped(probeCtx, procspawn.LaunchSpec{
		Program:     spec.Command,
		Args:        args,
		Dir:         probeDir,
		WSLDistro:   wslDistro,
		EnvOverlay:  env,
		EnvToDelete: envToDelete,
	})
	if err != nil {
		return catalog.ProbeResult{}, err
	}
	defer func() { _ = piped.Close() }()

	var peer *jsonlrpc.Peer
	peer = jsonlrpc.NewPeerPaused(piped.Stdout, piped.Stdin, jsonlrpc.StreamCloser(piped.Stdout, piped.Stdin), jsonlrpc.Config{
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, _ json.RawMessage) (any, *jsonlrpc.RPCError) {
			return nil, &jsonlrpc.RPCError{Code: CodeMethodNotFound, Message: "probe rejects " + method}
		},
		OnCallTimeout: func(id int64, _ string) {
			_ = peer.Notify("$/cancel_request", map[string]any{"requestId": id})
		},
	})
	peer.Start()
	defer func() { _ = peer.Close() }()

	return ProbeWithPeer(probeCtx, peer, spec, probeDir)
}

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
	if !spec.KeepsEverySession {
		if sid, _ := sessResp["sessionId"].(string); sid != "" {
			_ = peer.Call(ctx, "session/delete", map[string]any{"sessionId": sid}, nil)
		}
	}
	rawModels, defModel := extractACPModels(sessResp)
	return finalizeACPProbeResult(spec, rawModels, defModel)
}

func probeModelsByCommand(ctx context.Context, spec LaunchSpec, scope catalog.Scope) (catalog.ProbeResult, error) {
	runCtx := ctx
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
	}
	envOverlay, envToDelete := BuildLaunchEnv(spec, adapters.SessionConfig{
		AccountHome: strings.TrimSpace(scope.AccountKey),
	})
	var stdout bytes.Buffer
	jp, err := procspawn.Start(runCtx, procspawn.LaunchSpec{
		Program:     spec.Command,
		Args:        spec.ModelListingArgs,
		WSLDistro:   strings.TrimSpace(scope.WSLDistro),
		EnvOverlay:  envOverlay,
		EnvToDelete: envToDelete,
		Stdout:      &stdout,
	})
	if err != nil {
		return catalog.ProbeResult{}, err
	}
	stopWatch := context.AfterFunc(runCtx, func() {
		_ = jp.Terminate()
	})
	waitErr := jp.Wait()
	stopWatch()
	_ = jp.Close()
	if waitErr != nil {
		return catalog.ProbeResult{}, waitErr
	}
	return ParseCommandModelListing(spec.Agent, stdout.String())
}

// ParseCommandModelListing parses stdout from a CLI's command-based model listing
// (kiro JSON, qwen-code/qoder-cn --list-models, or opencode/kilo/mimo-code models).
func ParseCommandModelListing(agent, stdout string) (catalog.ProbeResult, error) {
	switch agent {
	case "kiro":
		var doc struct {
			Models []struct {
				ModelID     string `json:"model_id"`
				Description string `json:"description"`
			} `json:"models"`
			DefaultModel string `json:"default_model"`
		}
		if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
			return catalog.ProbeResult{}, err
		}
		models := make([]catalog.ModelInfo, 0, len(doc.Models))
		for _, m := range doc.Models {
			if strings.TrimSpace(m.ModelID) == "" {
				continue
			}
			models = append(models, catalog.ModelInfo{ID: m.ModelID, DisplayName: m.ModelID})
		}
		if len(models) == 0 {
			return catalog.ProbeResult{}, errors.New("acp: kiro model listing returned no models")
		}
		return catalog.ProbeResult{Models: models, DefaultModel: doc.DefaultModel}, nil

	case "qwen-code", "qoder-cn":
		seen := make(map[string]bool)
		var models []catalog.ModelInfo
		var defModel string
		for _, rawLine := range strings.Split(strings.ReplaceAll(stdout, "\r\n", "\n"), "\n") {
			line := strings.TrimSpace(reANSIEscape.ReplaceAllString(rawLine, ""))
			if line == "" || line == "MODEL" || reHeaderRuleLine.MatchString(line) {
				continue
			}
			var id, label string
			if m := reParenModelListing.FindStringSubmatch(line); len(m) == 3 {
				label = strings.TrimSpace(m[1])
				id = m[2]
			} else if !strings.ContainsAny(line, " \t") && !strings.HasSuffix(line, ":") &&
				!strings.HasSuffix(line, ".") && !strings.HasSuffix(line, ",") && !strings.HasSuffix(line, ";") {
				id = line
				label = line
			}
			if id == "" || strings.HasPrefix(id, "-") || strings.HasSuffix(id, "…") || seen[id] {
				continue
			}
			seen[id] = true
			if strings.EqualFold(id, "auto") && defModel == "" {
				defModel = id
			}
			models = append(models, catalog.ModelInfo{ID: id, DisplayName: label})
		}
		if len(models) == 0 {
			return catalog.ProbeResult{}, errors.New("acp: command model listing returned no models")
		}
		return catalog.ProbeResult{Models: models, DefaultModel: defModel}, nil

	default:
		seen := make(map[string]bool)
		var models []catalog.ModelInfo
		for _, rawLine := range strings.Split(strings.ReplaceAll(stdout, "\r\n", "\n"), "\n") {
			line := strings.TrimSpace(reANSIEscape.ReplaceAllString(rawLine, ""))
			if line == "" || strings.HasPrefix(line, "{") || strings.HasPrefix(line, "}") ||
				strings.HasPrefix(line, `"`) || strings.ContainsAny(line, " \t") {
				continue
			}
			if strings.ContainsRune(line, '/') && !seen[line] {
				seen[line] = true
				models = append(models, catalog.ModelInfo{ID: line, DisplayName: line})
			}
		}
		if len(models) == 0 {
			return catalog.ProbeResult{}, errors.New("acp: command model listing returned no models")
		}
		return catalog.ProbeResult{Models: models}, nil
	}
}

func finalizeACPProbeResult(spec LaunchSpec, raw []RawModelEntry, defaultModel string) (catalog.ProbeResult, error) {
	if len(raw) == 0 {
		return catalog.ProbeResult{}, errors.New("acp: server returned no models")
	}
	if spec.Agent == "antigravity" {
		models := FoldAntigravityModels(raw)
		if fam, _, lvl, ok := parseAntigravityLevelModelID(defaultModel); ok {
			for i := range models {
				if models[i].ID == fam {
					defaultModel = fam
					models[i].DefaultEffort = lvl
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
