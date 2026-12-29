package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/core/bots/relay/edgeproxy"
	"github.com/Rycen7822/NeoWarp/core/controlspec"
	"github.com/Rycen7822/NeoWarp/core/mcpserver"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/pathguard"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

var proxyRetryBackoffs = []time.Duration{
	50 * time.Millisecond,
	100 * time.Millisecond,
	200 * time.Millisecond,
	300 * time.Millisecond,
	500 * time.Millisecond,
	500 * time.Millisecond,
	750 * time.Millisecond,
	750 * time.Millisecond,
	1000 * time.Millisecond,
	1000 * time.Millisecond,
}

type edgeMCPStateDoc struct {
	Version          int                              `json:"version"`
	PreferredPort    int                              `json:"preferred_port"`
	PluginEnabled    bool                             `json:"plugin_enabled"`
	ExternalEnabled  bool                             `json:"external_enabled"`
	BotToolsUpstream string                           `json:"bot_tools_upstream,omitempty"`
	Tokens           []mcpserver.PersistedTokenRecord `json:"tokens,omitempty"`
}

type edgeMCPStateStore struct {
	path string
	mu   sync.Mutex
	doc  edgeMCPStateDoc
}

func newEdgeMCPStateStore(path string, initial edgeMCPStateDoc) *edgeMCPStateStore {
	s := &edgeMCPStateStore{
		path: strings.TrimSpace(path),
		doc:  initial,
	}
	s.doc.Version = 1
	if s.path != "" {
		if raw, err := os.ReadFile(s.path); err == nil {
			var loaded edgeMCPStateDoc
			if json.Unmarshal(raw, &loaded) == nil {
				loaded.Version = 1
				s.doc = loaded
			}
		}
	}
	return s
}

func (s *edgeMCPStateStore) snapshot() edgeMCPStateDoc {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := s.doc
	cp.Tokens = append([]mcpserver.PersistedTokenRecord(nil), s.doc.Tokens...)
	return cp
}

func (s *edgeMCPStateStore) Load() ([]mcpserver.PersistedTokenRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]mcpserver.PersistedTokenRecord(nil), s.doc.Tokens...), nil
}

func (s *edgeMCPStateStore) Save(records []mcpserver.PersistedTokenRecord) error {
	s.mu.Lock()
	s.doc.Version = 1
	s.doc.Tokens = append([]mcpserver.PersistedTokenRecord(nil), records...)
	raw, err := json.MarshalIndent(s.doc, "", "  ")
	path := s.path
	s.mu.Unlock()
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return writeEdgeAtomic0600(path, raw)
}

func (s *edgeMCPStateStore) updateMeta(fn func(doc *edgeMCPStateDoc)) error {
	s.mu.Lock()
	fn(&s.doc)
	s.doc.Version = 1
	raw, err := json.MarshalIndent(s.doc, "", "  ")
	path := s.path
	s.mu.Unlock()
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return writeEdgeAtomic0600(path, raw)
}

type edgeMCPGateway struct {
	dataDir    string
	version    string
	stateStore *edgeMCPStateStore
	mcpSrv     *mcpserver.Server
	botProxy   *edgeproxy.BotToolsProxy
	gateway    *edgeproxy.Gateway

	mu             sync.RWMutex
	primaryEP      ipc.Endpoint
	proxyAuthToken string
	retryBackoffs  []time.Duration
	externalRawTok string

	primaryMu      sync.Mutex
	primaryCli     *ipc.Client
	primaryCliAddr string
	closed         bool
}

func newEdgeMCPGateway(
	dataDir, version string,
	primaryOverride *ipc.Endpoint,
	preferredPort int,
) *edgeMCPGateway {
	initial := edgeMCPStateDoc{
		Version:       1,
		PreferredPort: preferredPort,
	}
	if fs, err := config.NewFileStore(dataDir); err == nil {
		if settings, lerr := fs.Load(context.Background()); lerr == nil {
			initial.PluginEnabled = settings.AgentSelfControlPluginEnabled
			initial.ExternalEnabled = settings.EffectiveAgentSelfControlExternalClients()
		}
	}
	statePath := ""
	receiptPath := ""
	if strings.TrimSpace(dataDir) != "" {
		statePath = filepath.Join(dataDir, "run", "edge-mcp-state.json")
		receiptPath = filepath.Join(dataDir, "run", "edge-mcp-receipts.json")
	}
	stateStore := newEdgeMCPStateStore(statePath, initial)
	loaded := stateStore.snapshot()
	if preferredPort > 0 && loaded.PreferredPort == 0 {
		loaded.PreferredPort = preferredPort
		_ = stateStore.updateMeta(func(doc *edgeMCPStateDoc) {
			doc.PreferredPort = preferredPort
		})
	}

	var primaryEP ipc.Endpoint
	if primaryOverride != nil && strings.TrimSpace(primaryOverride.Address) != "" {
		primaryEP = *primaryOverride
	} else if strings.TrimSpace(dataDir) != "" {
		primaryEP, _ = ipc.DefaultEndpoint(dataDir)
	}

	g := &edgeMCPGateway{
		dataDir:        dataDir,
		version:        version,
		stateStore:     stateStore,
		primaryEP:      primaryEP,
		proxyAuthToken: strings.TrimSpace(os.Getenv("NEOWARP_EDGE_PROXY_TOKEN")),
		retryBackoffs:  append([]time.Duration(nil), proxyRetryBackoffs...),
	}
	var receipts controlspec.ReceiptStore
	if receiptPath != "" {
		receipts = mcpserver.NewFileReceiptStore(receiptPath, 0, 0)
	}
	g.mcpSrv = mcpserver.New(mcpserver.Config{
		ControlProxy:    g.proxyControlOp,
		Receipts:        receipts,
		TokenStore:      stateStore,
		ServerName:      mcpserver.DefaultServerName,
		ServerVersion:   version,
		PluginEnabled:   loaded.PluginEnabled,
		ExternalEnabled: loaded.ExternalEnabled,
	})
	g.botProxy = edgeproxy.NewBotToolsProxy(nil, nil)
	if loaded.BotToolsUpstream != "" {
		g.botProxy.SetUpstream(loaded.BotToolsUpstream)
	}
	g.gateway = edgeproxy.NewGateway(loaded.PreferredPort, g.mcpSrv, g.botProxy)

	if loaded.PreferredPort > 0 && len(loaded.Tokens) > 0 {
		_, _, _ = g.ensureListening()
	}
	return g
}

func (g *edgeMCPGateway) setRetryBackoffs(backoffs []time.Duration) {
	g.mu.Lock()
	g.retryBackoffs = append([]time.Duration(nil), backoffs...)
	g.mu.Unlock()
	g.botProxy.SetRetryBackoffs(backoffs)
}

func (g *edgeMCPGateway) primaryEndpoint() ipc.Endpoint {
	g.mu.RLock()
	ep := g.primaryEP
	g.mu.RUnlock()
	if strings.TrimSpace(ep.Address) == "" && strings.TrimSpace(g.dataDir) != "" {
		if def, err := ipc.DefaultEndpoint(g.dataDir); err == nil {
			return def
		}
	}
	return ep
}

func (g *edgeMCPGateway) ensureListening() (string, int, error) {
	origin, port, err := g.gateway.EnsureListening()
	if err != nil {
		return "", 0, err
	}
	if g.stateStore != nil && port > 0 {
		snap := g.stateStore.snapshot()
		if snap.PreferredPort != port {
			_ = g.stateStore.updateMeta(func(doc *edgeMCPStateDoc) {
				doc.PreferredPort = port
			})
		}
	}
	return origin, port, nil
}

func (g *edgeMCPGateway) listening() bool {
	return g != nil && g.gateway != nil && g.gateway.Listening()
}

func (g *edgeMCPGateway) info(ensureStart bool) (rpcv1.EdgeMCPInfoResult, error) {
	pluginEnabled, externalEnabled := g.mcpSrv.Policy()
	if ensureStart {
		if _, _, err := g.ensureListening(); err != nil {
			return rpcv1.EdgeMCPInfoResult{}, err
		}
	}
	origin := g.gateway.Origin()
	port := g.gateway.Port()
	mcpURL := ""
	if origin != "" {
		mcpURL = strings.TrimRight(origin, "/") + "/ade/mcp"
	}
	return rpcv1.EdgeMCPInfoResult{
		Enabled:                pluginEnabled,
		ExternalEnabled:        externalEnabled,
		ExternalClientsEnabled: externalEnabled,
		URL:                    mcpURL,
		MCPURL:                 mcpURL,
		Origin:                 origin,
		Port:                   port,
		TokenID:                g.mcpSrv.ExternalTokenID(),
		ActiveTokens:           g.mcpSrv.ActiveTokenCount(),
		BotToolsUpstream:       g.botProxy.Upstream(),
	}, nil
}

func (g *edgeMCPGateway) close() {
	if g == nil {
		return
	}
	g.primaryMu.Lock()
	g.closed = true
	cli := g.primaryCli
	g.primaryCli = nil
	g.primaryCliAddr = ""
	g.primaryMu.Unlock()
	if cli != nil {
		_ = cli.Close()
	}
	if g.gateway != nil {
		_ = g.gateway.Close()
	}
}

func (g *edgeMCPGateway) proxyControlOp(
	ctx context.Context,
	caller mcpserver.CallerIdentity,
	op controlspec.Operation,
	args map[string]any,
) (any, error) {
	ep := g.primaryEndpoint()
	if strings.TrimSpace(ep.Address) == "" {
		return nil, mcpserver.ErrDispatcherUnavailable
	}
	g.mu.RLock()
	proxyTok := g.proxyAuthToken
	backoffs := append([]time.Duration(nil), g.retryBackoffs...)
	g.mu.RUnlock()

	payload := map[string]any{
		"operation":     op.Name,
		"arguments":     args,
		"preset":        string(caller.Preset),
		"initiator":     caller.Initiator,
		"session_id":    caller.SessionID,
		"bot_id":        caller.BotID,
		"worker_id":     caller.WorkerID,
		"project_id":    caller.ProjectID,
		"workspace_id":  caller.WorkspaceID,
		"tab_id":        caller.TabID,
		"pane_id":       caller.PaneID,
		"token_id":      caller.TokenID,
		"proxied_by":    "edge",
		"forward_depth": 1,
	}
	if proxyTok != "" {
		payload["proxy_auth_token"] = proxyTok
	}
	if v, ok := args["client_mutation_id"].(string); ok && strings.TrimSpace(v) != "" {
		payload["client_mutation_id"] = strings.TrimSpace(v)
	}
	if v, ok := args["replay_only"].(bool); ok && v {
		payload["replay_only"] = true
	}
	if v, ok := args["approval_id"].(string); ok && strings.TrimSpace(v) != "" {
		payload["approval_id"] = strings.TrimSpace(v)
	}

	var lastErr error
	for attempt := 0; attempt <= len(backoffs); attempt++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var out json.RawMessage
		err := g.callPrimaryOnce(ctx, g.primaryEndpoint(), rpcv1.MethodControlExecute, payload, &out)
		if err == nil {
			return out, nil
		}
		lastErr = err
		if !isRetryableProxyError(err) || attempt >= len(backoffs) {
			return nil, err
		}
		timer := time.NewTimer(backoffs[attempt])
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	return nil, lastErr
}

func (g *edgeMCPGateway) getPrimaryClient(ctx context.Context, ep ipc.Endpoint) (*ipc.Client, error) {
	addr := strings.TrimSpace(ep.Address)
	var stale *ipc.Client
	g.primaryMu.Lock()
	if g.closed {
		g.primaryMu.Unlock()
		return nil, ipc.ErrClientClosed
	}
	if g.primaryCli != nil {
		if !g.primaryCli.Closed() && g.primaryCliAddr == addr {
			cli := g.primaryCli
			g.primaryMu.Unlock()
			return cli, nil
		}
		stale = g.primaryCli
		g.primaryCli = nil
		g.primaryCliAddr = ""
	}
	g.primaryMu.Unlock()
	if stale != nil {
		_ = stale.Close()
	}

	dialCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	cli, err := ipc.Dial(dialCtx, ep, ipc.ClientConfig{})
	cancel()
	if err != nil {
		return nil, err
	}

	var toClose *ipc.Client
	g.primaryMu.Lock()
	if g.closed {
		g.primaryMu.Unlock()
		_ = cli.Close()
		return nil, ipc.ErrClientClosed
	}
	if g.primaryCli != nil && !g.primaryCli.Closed() && g.primaryCliAddr == addr {
		cur := g.primaryCli
		g.primaryMu.Unlock()
		_ = cli.Close()
		return cur, nil
	}
	toClose = g.primaryCli
	g.primaryCli = cli
	g.primaryCliAddr = addr
	g.primaryMu.Unlock()
	if toClose != nil {
		_ = toClose.Close()
	}
	return cli, nil
}

func (g *edgeMCPGateway) dropPrimaryClient(cli *ipc.Client) {
	if cli == nil {
		return
	}
	g.primaryMu.Lock()
	if g.primaryCli == cli {
		g.primaryCli = nil
		g.primaryCliAddr = ""
	}
	g.primaryMu.Unlock()
	_ = cli.Close()
}

func (g *edgeMCPGateway) resetPrimaryClient() {
	g.primaryMu.Lock()
	cli := g.primaryCli
	g.primaryCli = nil
	g.primaryCliAddr = ""
	g.primaryMu.Unlock()
	if cli != nil {
		_ = cli.Close()
	}
}

func (g *edgeMCPGateway) callPrimaryOnce(
	ctx context.Context,
	ep ipc.Endpoint,
	method string,
	params any,
	out any,
) error {
	cli, err := g.getPrimaryClient(ctx, ep)
	if err != nil {
		return err
	}
	err = cli.Call(ctx, method, params, out)
	if err != nil && (cli.Closed() || errors.Is(err, ipc.ErrClientClosed) || isRetryableProxyError(err)) {
		g.dropPrimaryClient(cli)
	}
	return err
}

func isRetryableProxyError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var rpcErr *rpcv1.Error
	if errors.As(err, &rpcErr) {
		return rpcErr.Code == rpcv1.CodePluginDraining || rpcErr.Code == rpcv1.CodePluginUnavailable
	}
	return true
}

func (s *edgeServer) registerMCPMethods() {
	s.ipcServer.Register(rpcv1.MethodEdgeMCPInfo, s.handleEdgeMCPInfo)
	s.ipcServer.Register(rpcv1.MethodEdgeMCPConfigure, s.handleEdgeMCPConfigure)
	s.ipcServer.Register(rpcv1.MethodEdgeMCPMintToken, s.handleEdgeMCPMintToken)
	s.ipcServer.Register(rpcv1.MethodEdgeMCPRevokeSession, s.handleEdgeMCPRevokeSession)
	s.ipcServer.Register(rpcv1.MethodEdgeMCPRevokeToken, s.handleEdgeMCPRevokeToken)
	s.ipcServer.Register(rpcv1.MethodEdgeMCPResetExternal, s.handleEdgeMCPResetExternal)
}

func (s *edgeServer) handleEdgeMCPInfo(_ context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		EnsureListening bool `json:"ensure_listening,omitempty"`
	}
	if err := decodeOptionalEdgeParams(raw, &params); err != nil {
		return nil, err
	}
	pluginEnabled, _ := s.mcp.mcpSrv.Policy()
	return s.mcp.info(params.EnsureListening || pluginEnabled)
}

func (s *edgeServer) handleEdgeMCPConfigure(_ context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.EdgeMCPConfigureParams
	if err := decodeOptionalEdgeParams(raw, &params); err != nil {
		return nil, err
	}

	curPlugin, curExt := s.mcp.mcpSrv.Policy()
	nextPlugin := curPlugin
	nextExt := curExt
	if params.PluginEnabled != nil {
		nextPlugin = *params.PluginEnabled
	}
	if params.ExternalEnabled != nil {
		nextExt = *params.ExternalEnabled
	}
	if params.ExternalClientsEnabled != nil {
		nextExt = *params.ExternalClientsEnabled
	}
	if !nextPlugin {
		nextExt = false
	}
	s.mcp.mcpSrv.SetPolicy(nextPlugin, nextExt)

	if params.PreferredPort != nil && *params.PreferredPort >= 0 && *params.PreferredPort <= 65535 {
		s.mcp.gateway.SetPreferredPort(*params.PreferredPort)
	}
	if strings.TrimSpace(params.PrimaryEndpoint) != "" {
		kind := ipc.TransportKind(strings.TrimSpace(params.PrimaryKind))
		if kind == "" {
			if runtime.GOOS == "windows" || strings.HasPrefix(params.PrimaryEndpoint, `\\.\pipe\`) {
				kind = ipc.TransportNamedPipe
			} else {
				kind = ipc.TransportUnixSocket
			}
		}
		nextAddr := strings.TrimSpace(params.PrimaryEndpoint)
		s.mcp.mu.Lock()
		changed := s.mcp.primaryEP.Address != nextAddr || s.mcp.primaryEP.Kind != kind
		s.mcp.primaryEP = ipc.Endpoint{Kind: kind, Address: nextAddr}
		s.mcp.mu.Unlock()
		if changed {
			s.mcp.resetPrimaryClient()
		}
	}
	if params.BotToolsUpstream != nil {
		s.mcp.botProxy.SetUpstream(*params.BotToolsUpstream)
	}
	if params.ProxyAuthToken != nil {
		s.mcp.mu.Lock()
		s.mcp.proxyAuthToken = strings.TrimSpace(*params.ProxyAuthToken)
		s.mcp.mu.Unlock()
	}

	var extToken string
	if nextPlugin && nextExt {
		s.mcp.mu.RLock()
		cachedExt := s.mcp.externalRawTok
		s.mcp.mu.RUnlock()
		if params.ResetExternalToken || (cachedExt == "" && s.mcp.mcpSrv.ExternalTokenID() == "") {
			tok, _, err := s.mcp.mcpSrv.ResetExternalTokenWithID()
			if err != nil {
				return nil, err
			}
			s.mcp.mu.Lock()
			s.mcp.externalRawTok = tok
			s.mcp.mu.Unlock()
			extToken = tok
		} else {
			extToken = cachedExt
		}
	} else {
		s.mcp.mu.Lock()
		s.mcp.externalRawTok = ""
		s.mcp.mu.Unlock()
	}

	ensureStart := params.EnsureListening || nextPlugin || (params.BotToolsUpstream != nil && *params.BotToolsUpstream != "")
	info, err := s.mcp.info(ensureStart)
	if err != nil {
		return nil, err
	}
	if s.mcp.stateStore != nil {
		_ = s.mcp.stateStore.updateMeta(func(doc *edgeMCPStateDoc) {
			doc.PluginEnabled = nextPlugin
			doc.ExternalEnabled = nextExt
			if info.Port > 0 {
				doc.PreferredPort = info.Port
			} else if params.PreferredPort != nil {
				doc.PreferredPort = *params.PreferredPort
			}
			if params.BotToolsUpstream != nil {
				doc.BotToolsUpstream = strings.TrimRight(strings.TrimSpace(*params.BotToolsUpstream), "/")
			}
		})
	}
	return rpcv1.EdgeMCPConfigureResult{
		EdgeMCPInfoResult: info,
		ExternalToken:     extToken,
	}, nil
}

func (s *edgeServer) handleEdgeMCPMintToken(_ context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.EdgeMCPMintTokenParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidEdgeParamsErr(err)
	}
	preset := controlspec.Preset(strings.TrimSpace(params.Preset))
	if !preset.Valid() {
		return nil, invalidEdgeParamsErr(fmt.Errorf("invalid preset %q", params.Preset))
	}
	origin, port, err := s.mcp.ensureListening()
	if err != nil {
		return nil, err
	}
	if params.RevokePriorSession && strings.TrimSpace(params.SessionID) != "" {
		s.mcp.mcpSrv.RevokeSession(params.SessionID)
	}
	tok, tokenID, err := s.mcp.mcpSrv.MintToken(mcpserver.CallerIdentity{
		Preset:      preset,
		Initiator:   strings.TrimSpace(params.Initiator),
		SessionID:   strings.TrimSpace(params.SessionID),
		BotID:       strings.TrimSpace(params.BotID),
		WorkerID:    strings.TrimSpace(params.WorkerID),
		ProjectID:   strings.TrimSpace(params.ProjectID),
		WorkspaceID: strings.TrimSpace(params.WorkspaceID),
		TabID:       strings.TrimSpace(params.TabID),
		PaneID:      strings.TrimSpace(params.PaneID),
	})
	if err != nil {
		if errors.Is(err, mcpserver.ErrPluginDisabled) || errors.Is(err, mcpserver.ErrExternalDisabled) {
			return nil, &rpcv1.Error{Code: rpcv1.CodeCapabilityDenied, Message: err.Error()}
		}
		return nil, invalidEdgeParamsErr(err)
	}
	mcpURL := strings.TrimRight(origin, "/") + "/ade/mcp"
	return rpcv1.EdgeMCPMintTokenResult{
		Token:   tok,
		TokenID: tokenID,
		URL:     mcpURL,
		MCPURL:  mcpURL,
		Origin:  origin,
		Port:    port,
	}, nil
}

func (s *edgeServer) handleEdgeMCPRevokeSession(_ context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.EdgeMCPRevokeSessionParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidEdgeParamsErr(err)
	}
	return rpcv1.EdgeMCPRevokeSessionResult{
		Revoked: s.mcp.mcpSrv.RevokeSession(params.SessionID),
	}, nil
}

func (s *edgeServer) handleEdgeMCPRevokeToken(_ context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.EdgeMCPRevokeTokenParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidEdgeParamsErr(err)
	}
	return rpcv1.EdgeMCPRevokeTokenResult{
		Revoked: s.mcp.mcpSrv.RevokeToken(params.TokenID),
	}, nil
}

func (s *edgeServer) handleEdgeMCPResetExternal(_ context.Context, _ json.RawMessage) (any, error) {
	origin, port, err := s.mcp.ensureListening()
	if err != nil {
		return nil, err
	}
	tok, tokenID, err := s.mcp.mcpSrv.ResetExternalTokenWithID()
	if err != nil {
		if errors.Is(err, mcpserver.ErrPluginDisabled) || errors.Is(err, mcpserver.ErrExternalDisabled) {
			return nil, &rpcv1.Error{Code: rpcv1.CodeCapabilityDenied, Message: err.Error()}
		}
		return nil, err
	}
	s.mcp.mu.Lock()
	s.mcp.externalRawTok = tok
	s.mcp.mu.Unlock()
	mcpURL := strings.TrimRight(origin, "/") + "/ade/mcp"
	return rpcv1.EdgeMCPResetExternalResult{
		Token:   tok,
		TokenID: tokenID,
		URL:     mcpURL,
		MCPURL:  mcpURL,
		Port:    port,
	}, nil
}

func writeEdgeAtomic0600(target string, data []byte) error {
	if strings.TrimSpace(target) == "" {
		return nil
	}
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	unlock := pathguard.LockPath(target)
	defer unlock()
	tmp, err := os.CreateTemp(dir, ".edge-mcp-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpPath)
		}
	}()
	if runtime.GOOS != "windows" {
		if err := tmp.Chmod(0o600); err != nil {
			_ = tmp.Close()
			return err
		}
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := pathguard.RenameAtomic(tmpPath, target); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(target, 0o600)
	}
	ok = true
	return nil
}

var _ http.Handler = (*edgeproxy.BotToolsProxy)(nil)
