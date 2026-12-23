package pi

import (
	"bytes"
	"context"
	"errors"
	"io"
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

	return ProbeWithStream(ctx, piped.Stdout, piped.Stdin)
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
}
