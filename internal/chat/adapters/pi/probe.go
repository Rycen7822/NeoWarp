package pi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/adapters"
	"github.com/Rycen7822/NeoWarp/internal/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/internal/chat/catalog"
	"github.com/Rycen7822/NeoWarp/internal/chat/procspawn"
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
	cmdName := strings.TrimSpace(a.Command)
	if cmdName == "" {
		cmdName = "pi"
	}
	ver := probeCLIVersion(ctx, cmdName)
	env := map[string]string{}
	if strings.TrimSpace(scope.AccountKey) != "" {
		env["PI_CODING_AGENT_DIR"] = strings.TrimSpace(scope.AccountKey)
	}

	piped, err := procspawn.StartPiped(ctx, procspawn.LaunchSpec{
		Program:    cmdName,
		Args:       ProbeArgs(ver),
		EnvOverlay: env,
	})
	if err != nil {
		return catalog.ProbeResult{}, err
	}
	defer func() { _ = piped.Close() }()

	return ProbeWithStream(ctx, piped.Stdout, piped.Stdin)
}

// ProbeWithStream queries get_state and get_available_models over an open Pi RPC stream.
func ProbeWithStream(ctx context.Context, r io.Reader, w io.WriteCloser) (catalog.ProbeResult, error) {
	sess := &Session{pending: make(map[string]chan piResponse)}
	var closer io.Closer = w
	if rc, ok := r.(io.Closer); ok {
		closer = multiCloser{w, rc}
	}
	sess.peer = jsonlrpc.NewPeer(r, w, closer, jsonlrpc.Config{
		OnRawLine: func(line []byte) bool {
			var probe struct {
				ID   string `json:"id"`
				Type string `json:"type"`
			}
			if json.Unmarshal(line, &probe) == nil && probe.Type == "extension_ui_request" {
				go func(id string) {
					_ = sess.peer.SendRaw(map[string]any{
						"type":      "extension_ui_response",
						"id":        id,
						"cancelled": true,
					})
				}(probe.ID)
				return true
			}
			return sess.handleRawLine(line)
		},
		OnClose: sess.onPeerClose,
	})
	defer func() { _ = sess.peer.Close() }()

	st, err := sess.GetState(ctx)
	if err != nil {
		return catalog.ProbeResult{}, err
	}
	var avail struct {
		Models []struct {
			ID            string `json:"id"`
			Name          string `json:"name"`
			Provider      string `json:"provider"`
			Reasoning     bool   `json:"reasoning"`
			ContextWindow int    `json:"contextWindow"`
		} `json:"models"`
	}
	if err := sess.Command(ctx, "get_available_models", nil, &avail); err != nil {
		return catalog.ProbeResult{}, err
	}
	models := make([]catalog.ModelInfo, 0, len(avail.Models))
	for _, m := range avail.Models {
		if m.ID == "" {
			continue
		}
		id := m.ID
		if m.Provider != "" && !strings.Contains(id, "/") {
			id = m.Provider + "/" + id
		}
		var efforts []string
		if m.Reasoning {
			efforts = []string{"low", "medium", "high"}
		}
		models = append(models, catalog.ModelInfo{
			ID:            id,
			DisplayName:   m.Name,
			Efforts:       efforts,
			ContextWindow: m.ContextWindow,
		})
	}
	if len(models) == 0 {
		return catalog.ProbeResult{}, errors.New("pi: get_available_models returned no models")
	}
	defaultModel := st.Model.ID
	if st.Model.Provider != "" && defaultModel != "" && !strings.Contains(defaultModel, "/") {
		defaultModel = st.Model.Provider + "/" + defaultModel
	}
	return catalog.ProbeResult{
		Models:       models,
		DefaultModel: defaultModel,
	}, nil
}

func probeCLIVersion(ctx context.Context, cmdName string) string {
	vCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var out bytes.Buffer
	jp, err := procspawn.Start(vCtx, procspawn.LaunchSpec{
		Program: cmdName,
		Args:    []string{"--version"},
		Stdout:  &out,
	})
	if err != nil {
		return ""
	}
	_ = jp.Wait()
	_ = jp.Close()
	return adapters.ExtractVersion(out.String())
}
