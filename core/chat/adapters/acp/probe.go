package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/core/chat/procspawn"
)

var (
	reANSIEscape        = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)
	reParenModelListing = regexp.MustCompile(`^(.*\S)\s+\(([^()\s]+)\)$`)
	reHeaderRuleLine    = regexp.MustCompile(`^-+$`)
)

// ProbeModels discovers models via CLI listing commands when available (such as
// `agy models`) and otherwise falls back to a short-lived ACP session probe.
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
		if errors.Is(cerr, catalog.ErrProbeUnavailable) {
			return res, cerr
		}
		if spec.Agent == "antigravity" {
			if !shouldFallbackAntigravityModelProbe(cerr) {
				return catalog.ProbeResult{}, cerr
			}
		} else if spec.Agent != "opencode" {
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

	runSessionProbe := func() (catalog.ProbeResult, error) {
		wslDistro := strings.TrimSpace(scope.WSLDistro)
		probeDir := "/tmp"
		if wslDistro == "" {
			tempDir, terr := cleanTempSubdir("", "neowarp-acp-probe-*")
			if terr != nil {
				return catalog.ProbeResult{}, terr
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

		piped, serr := procspawn.StartPiped(probeCtx, procspawn.LaunchSpec{
			Program:     spec.Command,
			Args:        args,
			Dir:         probeDir,
			WSLDistro:   wslDistro,
			EnvOverlay:  env,
			EnvToDelete: envToDelete,
		})
		if serr != nil {
			return catalog.ProbeResult{}, serr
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
	if spec.Agent == "antigravity" {
		var out catalog.ProbeResult
		var perr error
		_ = WithAntigravityHomeLock(antigravityHomeLockKey(scope.WSLDistro, scope.AccountKey), func() error {
			out, perr = runSessionProbe()
			return nil
		})
		return out, perr
	}
	return runSessionProbe()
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
		thoughtCfg := extractACPThoughtConfig(initResp)
		return finalizeACPProbeResultWithThought(spec, rawModels, defModel, thoughtCfg)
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
		closeTemporaryACPSession(ctx, peer, spec, sid)
	}
	rawModels, defModel := extractACPModels(sessResp)
	thoughtCfg := extractACPThoughtConfig(sessResp)
	if thoughtCfg.ConfigID == "" {
		thoughtCfg = extractACPThoughtConfig(initResp)
	}
	return finalizeACPProbeResultWithThought(spec, rawModels, defModel, thoughtCfg)
}

func (s *Session) ListCommands(_ context.Context) ([]adapters.SlashCommand, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.commands), nil
}

func parseACPAvailableCommands(raw []acpAvailableCommand, withheld []string) []adapters.SlashCommand {
	blocked := make(map[string]bool, len(withheld))
	for _, w := range withheld {
		if n := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(w), "/")); n != "" {
			blocked[n] = true
		}
	}
	seen := make(map[string]bool, len(raw))
	out := make([]adapters.SlashCommand, 0, len(raw))
	for _, c := range raw {
		name := strings.TrimPrefix(strings.TrimSpace(c.Name), "/")
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if seen[key] || blocked[key] {
			continue
		}
		seen[key] = true
		hint := ""
		if c.Input != nil {
			hint = strings.TrimSpace(c.Input.Hint)
		}
		source := "command"
		if c.Meta != nil {
			switch strings.ToLower(strings.TrimSpace(c.Meta.CommandCategory)) {
			case "skill", "prompt", "extension":
				source = strings.ToLower(strings.TrimSpace(c.Meta.CommandCategory))
			}
		}
		if source == "command" && strings.HasPrefix(key, "skill:") && len(key) > len("skill:") {
			source = "skill"
		}
		out = append(out, adapters.SlashCommand{
			Name:         name,
			Description:  strings.TrimSpace(c.Description),
			Source:       source,
			ArgumentHint: hint,
		})
	}
	return out
}

// ProbeCommands opens a short-lived ACP session in scope.CWD to capture
// available_commands_update notifications (skipped when the agent retains sessions).
func (a *Adapter) ProbeCommands(ctx context.Context, scope adapters.CommandScope) ([]adapters.SlashCommand, error) {
	spec, err := a.Spec()
	if err != nil {
		return nil, err
	}
	if spec.Agent == "antigravity" || spec.KeepsEverySession {
		return nil, nil
	}
	wslDistro := strings.TrimSpace(scope.WSLDistro)
	probeDir := strings.TrimSpace(scope.CWD)
	var cleanupDir string
	if probeDir == "" {
		if wslDistro != "" {
			probeDir = "/tmp"
		} else {
			tempDir, err := cleanTempSubdir("", "neowarp-acp-cmd-*")
			if err != nil {
				return nil, err
			}
			cleanupDir = tempDir
			probeDir = tempDir
		}
	}
	if cleanupDir != "" {
		defer func() { _ = os.RemoveAll(cleanupDir) }()
	}
	cfg := adapters.SessionConfig{
		CWD:            probeDir,
		WSLDistro:      wslDistro,
		PermissionMode: adapters.PermissionAsk,
		AccountHome:    strings.TrimSpace(scope.AccountKey),
	}
	env, envToDelete := BuildLaunchEnv(spec, cfg)
	args := BuildLaunchArgs(spec, cfg)
	piped, err := procspawn.StartPiped(ctx, procspawn.LaunchSpec{
		Program:     spec.Command,
		Args:        args,
		Dir:         probeDir,
		WSLDistro:   wslDistro,
		EnvOverlay:  env,
		EnvToDelete: envToDelete,
	})
	if err != nil {
		return nil, err
	}
	defer func() { _ = piped.Close() }()

	cmdCh := make(chan []adapters.SlashCommand, 1)
	var peer *jsonlrpc.Peer
	peer = jsonlrpc.NewPeerPaused(piped.Stdout, piped.Stdin, jsonlrpc.StreamCloser(piped.Stdout, piped.Stdin), jsonlrpc.Config{
		OnNotification: func(method string, params json.RawMessage) {
			if method != "session/update" {
				return
			}
			var payload acpNotificationPayload
			if json.Unmarshal(params, &payload) != nil || payload.Update.SessionUpdate != "available_commands_update" {
				return
			}
			cmds := parseACPAvailableCommands(payload.Update.AvailableCommands, spec.WithheldCommands)
			select {
			case cmdCh <- cmds:
			default:
			}
		},
		OnRequest: func(_ context.Context, _ json.RawMessage, method string, _ json.RawMessage) (any, *jsonlrpc.RPCError) {
			return nil, &jsonlrpc.RPCError{Code: CodeMethodNotFound, Message: "probe rejects " + method}
		},
		OnCallTimeout: func(id int64, _ string) {
			_ = peer.Notify("$/cancel_request", map[string]any{"requestId": id})
		},
	})
	peer.Start()
	defer func() { _ = peer.Close() }()

	if _, err := Initialize(ctx, peer, spec); err != nil {
		return nil, err
	}
	var sessResp map[string]any
	if err := peer.Call(ctx, "session/new", map[string]any{
		"cwd":        probeDir,
		"mcpServers": []any{},
	}, &sessResp); err != nil {
		return nil, classifyACPError(err)
	}
	var cmds []adapters.SlashCommand
	select {
	case cmds = <-cmdCh:
	case <-time.After(400 * time.Millisecond):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if sid, _ := sessResp["sessionId"].(string); sid != "" {
		closeTemporaryACPSession(ctx, peer, spec, sid)
	}
	return cmds, nil
}

func closeTemporaryACPSession(ctx context.Context, peer *jsonlrpc.Peer, spec LaunchSpec, sid string) {
	if spec.KeepsEverySession || sid == "" {
		return
	}
	first, second := "session/delete", "session/close"
	if spec.Agent == "antigravity" {
		first, second = "session/close", "session/delete"
	}
	if err := peer.Call(ctx, first, map[string]any{"sessionId": sid}, nil); err != nil {
		var rpcErr *jsonlrpc.RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == CodeMethodNotFound {
			_ = peer.Call(ctx, second, map[string]any{"sessionId": sid}, nil)
		}
	}
}

type antigravityModelsSubcommandUnsupportedError struct {
	err error
}

func (e antigravityModelsSubcommandUnsupportedError) Error() string { return e.err.Error() }
func (e antigravityModelsSubcommandUnsupportedError) Unwrap() error { return e.err }

func shouldFallbackAntigravityModelProbe(err error) bool {
	var unsupported antigravityModelsSubcommandUnsupportedError
	return errors.As(err, &unsupported)
}

func isAntigravityCLIAuthError(output string) bool {
	low := strings.ToLower(output)
	for _, needle := range []string{
		"not signed in",
		"sign in",
		"login required",
		"authentication required",
		"unauthenticated",
		"not authenticated",
		"agy login",
		"status 401",
		"http 401",
	} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

func isAntigravityModelsSubcommandUnsupported(output string) bool {
	low := strings.ToLower(output)
	for _, needle := range []string{
		"unknown command",
		"unknown subcommand",
		"unrecognized command",
		"no such command",
		"usage of agy",
	} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

func antigravityHomeLockKey(wslDistro, accountKey string) string {
	distro := strings.TrimSpace(wslDistro)
	acct := strings.TrimSpace(accountKey)
	if distro == "" {
		return acct
	}
	if acct == "" {
		return "wsl:" + distro
	}
	return "wsl:" + distro + ":" + acct
}

func firstMeaningfulCLIErrorLine(combined string) string {
	for _, rawLine := range strings.Split(strings.ReplaceAll(combined, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(reANSIEscape.ReplaceAllString(rawLine, ""))
		if line == "" {
			continue
		}
		if strings.EqualFold(line, "Fetching available models...") {
			continue
		}
		if len(line) > 200 {
			line = line[:200] + "..."
		}
		return line
	}
	return ""
}

func probeModelsByCommand(ctx context.Context, spec LaunchSpec, scope catalog.Scope) (catalog.ProbeResult, error) {
	wslDistro := strings.TrimSpace(scope.WSLDistro)
	envOverlay, envToDelete := BuildLaunchEnv(spec, adapters.SessionConfig{
		WSLDistro:   wslDistro,
		AccountHome: strings.TrimSpace(scope.AccountKey),
	})
	runCmd := func() (catalog.ProbeResult, error) {
		runCtx := ctx
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			timeout := 10 * time.Second
			if spec.Agent == "antigravity" {
				if agyTimeout := AntigravityProbeTimeout(runtime.GOOS); agyTimeout > timeout {
					timeout = agyTimeout
				}
				if wslDistro != "" && timeout < 25*time.Second {
					timeout = 25 * time.Second
				}
			}
			var cancel context.CancelFunc
			runCtx, cancel = context.WithTimeout(ctx, timeout)
			defer cancel()
		}
		var stdout, stderr bytes.Buffer
		jp, err := procspawn.Start(runCtx, procspawn.LaunchSpec{
			Program:     spec.Command,
			Args:        spec.ModelListingArgs,
			WSLDistro:   wslDistro,
			EnvOverlay:  envOverlay,
			EnvToDelete: envToDelete,
			Stdout:      &stdout,
			Stderr:      &stderr,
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
		combined := stdout.String() + "\n" + stderr.String()
		if waitErr != nil {
			if ctxErr := runCtx.Err(); ctxErr != nil {
				return catalog.ProbeResult{}, ctxErr
			}
			if spec.Agent == "antigravity" {
				if isAntigravityCLIAuthError(combined) {
					return catalog.ProbeResult{UnavailableReason: "signedOut"}, catalog.ErrProbeUnavailable
				}
				if isAntigravityModelsSubcommandUnsupported(combined) {
					return catalog.ProbeResult{}, antigravityModelsSubcommandUnsupportedError{err: waitErr}
				}
			}
			if detail := firstMeaningfulCLIErrorLine(combined); detail != "" {
				return catalog.ProbeResult{}, fmt.Errorf("%w: %s", waitErr, detail)
			}
			return catalog.ProbeResult{}, waitErr
		}
		res, perr := ParseCommandModelListing(spec.Agent, stdout.String())
		if perr != nil && spec.Agent == "antigravity" && isAntigravityCLIAuthError(combined) {
			return catalog.ProbeResult{UnavailableReason: "signedOut"}, catalog.ErrProbeUnavailable
		}
		return res, perr
	}
	if spec.Agent == "antigravity" {
		var out catalog.ProbeResult
		var rerr error
		_ = WithAntigravityHomeLock(antigravityHomeLockKey(wslDistro, scope.AccountKey), func() error {
			out, rerr = runCmd()
			return nil
		})
		return out, rerr
	}
	return runCmd()
}

func parseAntigravityCommandModelListing(stdout string) (catalog.ProbeResult, error) {
	seen := make(map[string]bool)
	var raw []RawModelEntry
	for _, rawLine := range strings.Split(strings.ReplaceAll(stdout, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(reANSIEscape.ReplaceAllString(rawLine, ""))
		if line == "" {
			continue
		}
		var id, name string
		if left, right, ok := strings.Cut(line, "\t"); ok {
			id = strings.TrimSpace(left)
			name = strings.TrimSpace(right)
		} else if !strings.ContainsAny(line, " \t") &&
			!strings.HasSuffix(line, ":") && !strings.HasSuffix(line, ".") &&
			!strings.HasSuffix(line, ",") && !strings.HasSuffix(line, ";") {
			id = line
			name = line
		}
		if id == "" || strings.HasPrefix(id, "-") || strings.ContainsAny(id, " \t") || seen[id] {
			continue
		}
		seen[id] = true
		if name == "" {
			name = id
		}
		raw = append(raw, RawModelEntry{ID: id, Name: name})
	}
	if len(raw) == 0 {
		return catalog.ProbeResult{}, errors.New("acp: antigravity model listing returned no models")
	}
	return catalog.ProbeResult{Models: FoldAntigravityModels(raw)}, nil
}

// ParseCommandModelListing parses stdout from a CLI's command-based model listing
// (antigravity TSV, kiro JSON, qwen-code/qoder-cn --list-models, or opencode/kilo/mimo-code models).
func ParseCommandModelListing(agent, stdout string) (catalog.ProbeResult, error) {
	switch agent {
	case "antigravity":
		return parseAntigravityCommandModelListing(stdout)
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
		seen := make(map[string]int)
		var models []catalog.ModelInfo
		lines := strings.Split(strings.ReplaceAll(stdout, "\r\n", "\n"), "\n")
		for i := 0; i < len(lines); i++ {
			line := strings.TrimSpace(reANSIEscape.ReplaceAllString(lines[i], ""))
			if line == "" {
				continue
			}
			if strings.HasPrefix(line, "{") {
				if len(models) == 0 {
					continue
				}
				var jb strings.Builder
				depth := 0
				for ; i < len(lines); i++ {
					part := reANSIEscape.ReplaceAllString(lines[i], "")
					jb.WriteString(part)
					jb.WriteByte('\n')
					depth += strings.Count(part, "{") - strings.Count(part, "}")
					if depth <= 0 {
						break
					}
				}
				if win := parseVerboseModelContextWindow(jb.String()); win > 0 && models[len(models)-1].ContextWindow <= 0 {
					models[len(models)-1].ContextWindow = win
				}
				continue
			}
			if strings.HasPrefix(line, "}") || strings.HasPrefix(line, `"`) || strings.ContainsAny(line, " \t") {
				continue
			}
			if strings.ContainsRune(line, '/') {
				if _, exists := seen[line]; !exists {
					seen[line] = len(models)
					models = append(models, catalog.ModelInfo{ID: line, DisplayName: line})
				}
			}
		}
		if len(models) == 0 {
			return catalog.ProbeResult{}, errors.New("acp: command model listing returned no models")
		}
		return catalog.ProbeResult{Models: models}, nil
	}
}

func parseVerboseModelContextWindow(rawJSON string) int {
	var doc struct {
		ContextWindow    int `json:"contextWindow"`
		ContextWindowSnk int `json:"context_window"`
		MaxContextTokens int `json:"maxContextTokens"`
		Limit            *struct {
			Context int `json:"context"`
		} `json:"limit"`
	}
	if json.Unmarshal([]byte(rawJSON), &doc) != nil {
		return 0
	}
	if doc.Limit != nil && doc.Limit.Context > 0 {
		return doc.Limit.Context
	}
	if doc.ContextWindow > 0 {
		return doc.ContextWindow
	}
	if doc.ContextWindowSnk > 0 {
		return doc.ContextWindowSnk
	}
	return doc.MaxContextTokens
}

type acpThoughtConfig struct {
	ConfigID      string
	Efforts       []string
	DefaultEffort string
}

func finalizeACPProbeResult(spec LaunchSpec, raw []RawModelEntry, defaultModel string) (catalog.ProbeResult, error) {
	return finalizeACPProbeResultWithThought(spec, raw, defaultModel, acpThoughtConfig{})
}

func finalizeACPProbeResultWithThought(
	spec LaunchSpec,
	raw []RawModelEntry,
	defaultModel string,
	thoughtCfg acpThoughtConfig,
) (catalog.ProbeResult, error) {
	if len(raw) == 0 {
		return catalog.ProbeResult{}, errors.New("acp: server returned no models")
	}
	var models []catalog.ModelInfo
	if spec.Agent == "antigravity" {
		models = FoldAntigravityModels(raw)
		if fam, _, lvl, ok := parseAntigravityLevelModelID(defaultModel); ok {
			for i := range models {
				if models[i].ID == fam {
					defaultModel = fam
					models[i].DefaultEffort = lvl
					break
				}
			}
		}
	} else {
		models = make([]catalog.ModelInfo, 0, len(raw))
		for _, m := range raw {
			models = append(models, catalog.ModelInfo{ID: m.ID, DisplayName: m.Name, ContextWindow: m.ContextWindow})
		}
	}
	if len(thoughtCfg.Efforts) > 0 {
		for i := range models {
			if len(models[i].Efforts) == 0 {
				models[i].Efforts = append([]string(nil), thoughtCfg.Efforts...)
			}
			if models[i].DefaultEffort == "" && thoughtCfg.DefaultEffort != "" &&
				slices.Contains(models[i].Efforts, thoughtCfg.DefaultEffort) {
				models[i].DefaultEffort = thoughtCfg.DefaultEffort
			}
		}
	}
	return catalog.ProbeResult{Models: models, DefaultModel: defaultModel}, nil
}

func extractACPThoughtConfig(resp map[string]any) acpThoughtConfig {
	opts, ok := resp["configOptions"].([]any)
	if !ok {
		return acpThoughtConfig{}
	}
	var best acpThoughtConfig
	for _, item := range opts {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		typ, _ := m["type"].(string)
		if typ != "" && typ != "select" {
			continue
		}
		id := strings.TrimSpace(firstString(m, "id"))
		cat := strings.TrimSpace(firstString(m, "category"))
		isThought := cat == "thought_level" || (cat == "" && isACPThoughtConfigID(id))
		if !isThought || id == "" {
			continue
		}
		choices := extractACPSelectOptionValues(m["options"])
		if len(choices) == 0 {
			continue
		}
		if best.ConfigID == "" || len(choices) > len(best.Efforts) {
			defEff := strings.TrimSpace(firstString(m, "currentValue"))
			if !slices.Contains(choices, defEff) {
				defEff = ""
			}
			best = acpThoughtConfig{
				ConfigID:      id,
				Efforts:       choices,
				DefaultEffort: defEff,
			}
		}
	}
	return best
}

func isACPThoughtConfigID(id string) bool {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "thought_level", "reasoning_effort", "effort", "reasoning":
		return true
	default:
		return false
	}
}

func extractACPSelectOptionValues(raw any) []string {
	list, ok := raw.([]any)
	if !ok {
		return nil
	}
	var out []string
	appendVal := func(v string) {
		v = strings.TrimSpace(v)
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if nested, ok := m["options"].([]any); ok {
			for _, sub := range nested {
				if sm, ok := sub.(map[string]any); ok {
					appendVal(firstString(sm, "value"))
				}
			}
			continue
		}
		appendVal(firstString(m, "value"))
	}
	return out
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
				ctxWin, _ := firstInt(m, "contextWindow", "context_window", "maxContextTokens")
				if id != "" {
					raw = append(raw, RawModelEntry{ID: id, Name: name, ContextWindow: ctxWin})
				}
			}
		}
	}
	if len(raw) == 0 {
		if opts, ok := resp["configOptions"].([]any); ok {
			for _, item := range opts {
				m, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if m["id"] != "model" && m["category"] != "model" {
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
						if nested, ok := o["options"].([]any); ok {
							for _, sub := range nested {
								if sm, ok := sub.(map[string]any); ok {
									id, _ := sm["value"].(string)
									name, _ := sm["name"].(string)
									ctxWin, _ := firstInt(sm, "contextWindow", "context_window", "maxContextTokens")
									if id != "" {
										raw = append(raw, RawModelEntry{ID: id, Name: name, ContextWindow: ctxWin})
									}
								}
							}
							continue
						}
						id, _ := o["value"].(string)
						name, _ := o["name"].(string)
						ctxWin, _ := firstInt(o, "contextWindow", "context_window", "maxContextTokens")
						if id != "" {
							raw = append(raw, RawModelEntry{ID: id, Name: name, ContextWindow: ctxWin})
						}
					}
				}
			}
		}
	}
	return raw, defaultModel
}
