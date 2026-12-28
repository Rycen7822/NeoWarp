package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/core/workspace"
	wslsp "github.com/Rycen7822/NeoWarp/core/workspace/lsp"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type lspLeaseRecord struct {
	id      string
	key     wslsp.ServerKey
	conn    workspace.LSPConn
	release func()
}

type lspSessionRecord struct {
	key         wslsp.ServerKey
	conn        workspace.LSPConn
	release     func()
	initialized bool
}

type edgeLSPHost struct {
	mgr    *wslsp.Manager
	ipcSrv *ipc.Server

	mu          sync.Mutex
	leases      map[string]*lspLeaseRecord
	sessions    map[wslsp.ServerKey]*lspSessionRecord
	diagnostics map[wslsp.ServerKey]map[string]json.RawMessage
}

func newEdgeLSPHost(ipcSrv *ipc.Server, customLauncher wslsp.Launcher) *edgeLSPHost {
	h := &edgeLSPHost{
		ipcSrv:      ipcSrv,
		leases:      make(map[string]*lspLeaseRecord),
		sessions:    make(map[wslsp.ServerKey]*lspSessionRecord),
		diagnostics: make(map[wslsp.ServerKey]map[string]json.RawMessage),
	}
	launcher := customLauncher
	if launcher == nil {
		launcher = wslsp.LauncherFunc(func(ctx context.Context, lang string, ws workspace.Workspace) (wslsp.ServerInstance, error) {
			key := wslsp.ServerKey{Language: wslsp.NormalizeLanguage(lang), WorkspaceID: ws.ID}
			stdio := &wslsp.StdioLauncher{
				OnNotification: func(method string, params json.RawMessage) {
					h.handleNotification(key, method, params)
				},
			}
			return stdio.Start(ctx, lang, ws)
		})
	}
	h.mgr = wslsp.NewManager(wslsp.ManagerConfig{Launcher: launcher})
	return h
}

func (h *edgeLSPHost) handleNotification(key wslsp.ServerKey, method string, params json.RawMessage) {
	if method == "textDocument/publishDiagnostics" {
		var payload struct {
			URI         string          `json:"uri"`
			Diagnostics json.RawMessage `json:"diagnostics"`
		}
		if json.Unmarshal(params, &payload) == nil && strings.TrimSpace(payload.URI) != "" {
			uri := strings.TrimSpace(payload.URI)
			h.mu.Lock()
			byURI := h.diagnostics[key]
			if byURI == nil {
				byURI = make(map[string]json.RawMessage)
				h.diagnostics[key] = byURI
			}
			byURI[uri] = append(json.RawMessage(nil), payload.Diagnostics...)
			h.mu.Unlock()
		}
	}
	if h.ipcSrv != nil {
		_, _ = h.ipcSrv.PublishEvent("lsp", rpcv1.MethodLSPEvent, map[string]any{
			"language":     key.Language,
			"workspace_id": string(key.WorkspaceID),
			"method":       method,
			"params":       params,
		})
	}
}

func (h *edgeLSPHost) recordDiagnostics(key wslsp.ServerKey, uri string, diagnostics json.RawMessage) {
	h.mu.Lock()
	byURI := h.diagnostics[key]
	if byURI == nil {
		byURI = make(map[string]json.RawMessage)
		h.diagnostics[key] = byURI
	}
	byURI[uri] = append(json.RawMessage(nil), diagnostics...)
	h.mu.Unlock()
}

func (h *edgeLSPHost) clearDiagnosticsURI(key wslsp.ServerKey, uri string) {
	clean := strings.TrimSpace(uri)
	if clean == "" {
		return
	}
	h.mu.Lock()
	if byURI := h.diagnostics[key]; byURI != nil {
		delete(byURI, clean)
		if len(byURI) == 0 {
			delete(h.diagnostics, key)
		}
	}
	h.mu.Unlock()
}

func (h *edgeLSPHost) activeCount() int {
	if h == nil || h.mgr == nil {
		return 0
	}
	return h.mgr.ActiveCount()
}

func (h *edgeLSPHost) close() {
	if h == nil {
		return
	}
	h.mu.Lock()
	clear(h.leases)
	clear(h.sessions)
	clear(h.diagnostics)
	h.mu.Unlock()
	if h.mgr != nil {
		_ = h.mgr.Close()
	}
}

func targetToWorkspace(t rpcv1.LSPTarget) (string, workspace.Workspace, error) {
	lang := wslsp.NormalizeLanguage(t.Language)
	if lang == "" {
		return "", workspace.Workspace{}, errors.New("lsp language is required")
	}
	wsID := strings.TrimSpace(t.WorkspaceID)
	if wsID == "" {
		wsID = "default"
	}
	hostKind := workspace.HostKind(strings.TrimSpace(t.HostKind))
	if hostKind == "" {
		hostKind = workspace.HostLocal
	}
	hostID := workspace.HostID(strings.TrimSpace(t.HostID))
	if hostID == "" {
		if hostKind == workspace.HostWSL && strings.TrimSpace(t.Distro) != "" {
			hostID = workspace.HostID(strings.TrimSpace(t.Distro))
		} else {
			hostID = "local"
		}
	}
	rootURI := strings.TrimSpace(t.RootURI)
	if rootURI == "" && strings.TrimSpace(t.RootDir) != "" {
		rootURI = pathToFileURI(t.RootDir)
	}
	ws := workspace.Workspace{
		ID: workspace.WorkspaceID(wsID),
		Host: workspace.Host{
			Kind:   hostKind,
			ID:     hostID,
			Distro: strings.TrimSpace(t.Distro),
		},
		RootURI: rootURI,
	}
	if err := ws.Host.Validate(); err != nil {
		return "", workspace.Workspace{}, err
	}
	return lang, ws, nil
}

func pathToFileURI(raw string) string {
	clean := filepath.Clean(strings.TrimSpace(raw))
	if clean == "" {
		return ""
	}
	slash := filepath.ToSlash(clean)
	if runtime.GOOS == "windows" && !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	u := url.URL{Scheme: "file", Path: slash}
	return u.String()
}

func newLSPLeaseID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "lsp-" + hex.EncodeToString(b[:])
}

func (h *edgeLSPHost) resolveConn(
	ctx context.Context,
	leaseID string,
	target rpcv1.LSPTarget,
	autoInit bool,
) (workspace.LSPConn, wslsp.ServerKey, error) {
	if cleanLease := strings.TrimSpace(leaseID); cleanLease != "" {
		h.mu.Lock()
		rec := h.leases[cleanLease]
		h.mu.Unlock()
		if rec != nil {
			return rec.conn, rec.key, nil
		}
	}
	lang, ws, err := targetToWorkspace(target)
	if err != nil {
		return nil, wslsp.ServerKey{}, invalidEdgeParamsErr(err)
	}
	key := wslsp.ServerKey{Language: lang, WorkspaceID: ws.ID}

	h.mu.Lock()
	sess := h.sessions[key]
	h.mu.Unlock()

	if sess == nil {
		conn, rel, aerr := h.mgr.Acquire(ctx, lang, ws)
		if aerr != nil {
			return nil, key, mapLSPError(aerr)
		}
		h.mu.Lock()
		if existing := h.sessions[key]; existing != nil {
			sess = existing
			h.mu.Unlock()
			rel()
		} else {
			sess = &lspSessionRecord{key: key, conn: conn, release: rel}
			h.sessions[key] = sess
			h.mu.Unlock()
		}
	}

	if autoInit {
		h.ensureInitialized(ctx, sess, ws.RootURI)
	}
	return sess.conn, key, nil
}

func (h *edgeLSPHost) ensureInitialized(ctx context.Context, sess *lspSessionRecord, rootURI string) {
	h.mu.Lock()
	if sess.initialized {
		h.mu.Unlock()
		return
	}
	sess.initialized = true
	h.mu.Unlock()

	params := map[string]any{
		"processId":    nil,
		"capabilities": map[string]any{},
	}
	if rootURI != "" {
		params["rootUri"] = rootURI
	}
	_ = sess.conn.Call(ctx, "initialize", params, nil)
	_ = sess.conn.Notify(ctx, "initialized", map[string]any{})
}

func (s *edgeServer) registerLSPMethods() {
	s.ipcServer.Register(rpcv1.MethodLSPAcquire, s.handleLSPAcquire)
	s.ipcServer.Register(rpcv1.MethodLSPRelease, s.handleLSPRelease)
	s.ipcServer.Register(rpcv1.MethodLSPCall, s.handleLSPCall)
	s.ipcServer.Register(rpcv1.MethodLSPNotify, s.handleLSPNotify)
	s.ipcServer.Register(rpcv1.MethodLSPOpen, s.handleLSPOpen)
	s.ipcServer.Register(rpcv1.MethodLSPChange, s.handleLSPChange)
	s.ipcServer.Register(rpcv1.MethodLSPClose, s.handleLSPClose)
	s.ipcServer.Register(rpcv1.MethodLSPHover, s.handleLSPHover)
	s.ipcServer.Register(rpcv1.MethodLSPDefinition, s.handleLSPDefinition)
	s.ipcServer.Register(rpcv1.MethodLSPCompletion, s.handleLSPCompletion)
	s.ipcServer.Register(rpcv1.MethodLSPDiagnostics, s.handleLSPDiagnostics)
	s.ipcServer.Register(rpcv1.MethodLSPStatus, s.handleLSPStatus)
	s.ipcServer.Register(rpcv1.MethodLSPShutdown, s.handleLSPShutdown)
	s.ipcServer.Register(rpcv1.MethodLSPAnnotate, s.handleLSPAnnotate)
	s.ipcServer.Register(rpcv1.MethodLSPCapabilities, s.handleLSPCapabilities)
}

func (s *edgeServer) handleLSPAcquire(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.LSPAcquireParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidEdgeParamsErr(err)
	}
	lang, ws, err := targetToWorkspace(params.LSPTarget)
	if err != nil {
		return nil, invalidEdgeParamsErr(err)
	}
	conn, rel, err := s.lsp.mgr.Acquire(ctx, lang, ws)
	if err != nil {
		return nil, mapLSPError(err)
	}
	leaseID := newLSPLeaseID()
	key := wslsp.ServerKey{Language: lang, WorkspaceID: ws.ID}
	s.lsp.mu.Lock()
	s.lsp.leases[leaseID] = &lspLeaseRecord{id: leaseID, key: key, conn: conn, release: rel}
	s.lsp.mu.Unlock()
	return rpcv1.LSPAcquireResult{
		LeaseID:     leaseID,
		Language:    lang,
		WorkspaceID: string(ws.ID),
		Active:      true,
	}, nil
}

func (s *edgeServer) handleLSPRelease(_ context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.LSPReleaseParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidEdgeParamsErr(err)
	}
	leaseID := strings.TrimSpace(params.LeaseID)
	s.lsp.mu.Lock()
	rec := s.lsp.leases[leaseID]
	delete(s.lsp.leases, leaseID)
	s.lsp.mu.Unlock()
	if rec != nil && rec.release != nil {
		rec.release()
	}
	return map[string]any{"ok": true}, nil
}

func (s *edgeServer) handleLSPCall(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.LSPCallParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidEdgeParamsErr(err)
	}
	method := strings.TrimSpace(params.Method)
	if method == "" {
		return nil, invalidEdgeParamsErr(errors.New("lsp method is required"))
	}
	conn, _, err := s.lsp.resolveConn(ctx, params.LeaseID, params.LSPTarget, false)
	if err != nil {
		return nil, err
	}
	var out json.RawMessage
	var callParams any
	if len(params.Params) > 0 {
		callParams = params.Params
	}
	if err := conn.Call(ctx, method, callParams, &out); err != nil {
		return nil, mapLSPError(err)
	}
	return rpcv1.LSPCallResult{Result: out}, nil
}

func (s *edgeServer) handleLSPNotify(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.LSPNotifyParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidEdgeParamsErr(err)
	}
	method := strings.TrimSpace(params.Method)
	if method == "" {
		return nil, invalidEdgeParamsErr(errors.New("lsp method is required"))
	}
	conn, key, err := s.lsp.resolveConn(ctx, params.LeaseID, params.LSPTarget, false)
	if err != nil {
		return nil, err
	}
	var notifyParams any
	if len(params.Params) > 0 {
		notifyParams = params.Params
	}
	if err := conn.Notify(ctx, method, notifyParams); err != nil {
		return nil, mapLSPError(err)
	}
	if method == "textDocument/publishDiagnostics" && len(params.Params) > 0 {
		s.lsp.handleNotification(key, method, params.Params)
	} else if method == "textDocument/didClose" && len(params.Params) > 0 {
		var doc struct {
			TextDocument struct {
				URI string `json:"uri"`
			} `json:"textDocument"`
		}
		if json.Unmarshal(params.Params, &doc) == nil {
			s.lsp.clearDiagnosticsURI(key, doc.TextDocument.URI)
		}
	}
	return map[string]any{"ok": true}, nil
}

func (s *edgeServer) handleLSPOpen(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.LSPOpenParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidEdgeParamsErr(err)
	}
	uri := strings.TrimSpace(params.URI)
	if uri == "" {
		return nil, invalidEdgeParamsErr(errors.New("uri is required"))
	}
	if strings.TrimSpace(params.Language) == "" {
		params.Language = wslsp.LanguageForPath(uri)
	}
	conn, key, err := s.lsp.resolveConn(ctx, params.LeaseID, params.LSPTarget, true)
	if err != nil {
		return nil, err
	}
	langID := strings.TrimSpace(params.LanguageID)
	if langID == "" {
		langID = key.Language
	}
	ver := params.Version
	if ver <= 0 {
		ver = 1
	}
	err = conn.Notify(ctx, "textDocument/didOpen", map[string]any{
		"textDocument": map[string]any{
			"uri":        uri,
			"languageId": langID,
			"version":    ver,
			"text":       params.Text,
		},
	})
	if err != nil {
		return nil, mapLSPError(err)
	}
	return map[string]any{"ok": true, "uri": uri, "language": key.Language, "workspace_id": string(key.WorkspaceID)}, nil
}

func (s *edgeServer) handleLSPChange(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.LSPChangeParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidEdgeParamsErr(err)
	}
	uri := strings.TrimSpace(params.URI)
	if uri == "" {
		return nil, invalidEdgeParamsErr(errors.New("uri is required"))
	}
	if strings.TrimSpace(params.Language) == "" {
		params.Language = wslsp.LanguageForPath(uri)
	}
	conn, _, err := s.lsp.resolveConn(ctx, params.LeaseID, params.LSPTarget, true)
	if err != nil {
		return nil, err
	}
	var contentChanges any
	if len(params.Changes) > 0 {
		contentChanges = params.Changes
	} else {
		contentChanges = []map[string]any{{"text": params.Text}}
	}
	err = conn.Notify(ctx, "textDocument/didChange", map[string]any{
		"textDocument":   map[string]any{"uri": uri, "version": params.Version},
		"contentChanges": contentChanges,
	})
	if err != nil {
		return nil, mapLSPError(err)
	}
	return map[string]any{"ok": true, "uri": uri}, nil
}

func (s *edgeServer) handleLSPClose(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.LSPCloseParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidEdgeParamsErr(err)
	}
	uri := strings.TrimSpace(params.URI)
	if uri == "" {
		return nil, invalidEdgeParamsErr(errors.New("uri is required"))
	}
	if strings.TrimSpace(params.Language) == "" {
		params.Language = wslsp.LanguageForPath(uri)
	}
	conn, key, err := s.lsp.resolveConn(ctx, params.LeaseID, params.LSPTarget, false)
	if err != nil {
		return nil, err
	}
	if err := conn.Notify(ctx, "textDocument/didClose", map[string]any{
		"textDocument": map[string]any{"uri": uri},
	}); err != nil {
		return nil, mapLSPError(err)
	}
	s.lsp.clearDiagnosticsURI(key, uri)
	return map[string]any{"ok": true, "uri": uri}, nil
}

func (s *edgeServer) handleLSPPositionRequest(
	ctx context.Context,
	raw json.RawMessage,
	lspMethod string,
) (any, error) {
	var params rpcv1.LSPPositionParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidEdgeParamsErr(err)
	}
	uri := strings.TrimSpace(params.URI)
	if uri == "" {
		return nil, invalidEdgeParamsErr(errors.New("uri is required"))
	}
	if strings.TrimSpace(params.Language) == "" {
		params.Language = wslsp.LanguageForPath(uri)
	}
	conn, _, err := s.lsp.resolveConn(ctx, params.LeaseID, params.LSPTarget, true)
	if err != nil {
		return nil, err
	}
	reqParams := map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"position": map[string]any{
			"line":      params.Position.Line,
			"character": params.Position.Character,
		},
	}
	var out json.RawMessage
	if err := conn.Call(ctx, lspMethod, reqParams, &out); err != nil {
		return nil, mapLSPError(err)
	}
	return rpcv1.LSPCallResult{Result: out}, nil
}

func (s *edgeServer) handleLSPHover(ctx context.Context, raw json.RawMessage) (any, error) {
	return s.handleLSPPositionRequest(ctx, raw, "textDocument/hover")
}

func (s *edgeServer) handleLSPDefinition(ctx context.Context, raw json.RawMessage) (any, error) {
	return s.handleLSPPositionRequest(ctx, raw, "textDocument/definition")
}

func (s *edgeServer) handleLSPCompletion(ctx context.Context, raw json.RawMessage) (any, error) {
	return s.handleLSPPositionRequest(ctx, raw, "textDocument/completion")
}

func (s *edgeServer) handleLSPDiagnostics(_ context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.LSPDiagnosticsParams
	if err := decodeOptionalEdgeParams(raw, &params); err != nil {
		return nil, err
	}
	lang := wslsp.NormalizeLanguage(params.Language)
	if lang == "" && strings.TrimSpace(params.URI) != "" {
		lang = wslsp.LanguageForPath(params.URI)
	}
	wsID := strings.TrimSpace(params.WorkspaceID)
	if wsID == "" {
		wsID = "default"
	}
	key := wslsp.ServerKey{Language: lang, WorkspaceID: workspace.WorkspaceID(wsID)}
	uri := strings.TrimSpace(params.URI)

	s.lsp.mu.Lock()
	byURI := s.lsp.diagnostics[key]
	res := rpcv1.LSPDiagnosticsResult{URI: uri}
	if uri != "" {
		if rawDiag, ok := byURI[uri]; ok {
			res.Diagnostics = append(json.RawMessage(nil), rawDiag...)
		} else {
			res.Diagnostics = json.RawMessage("[]")
		}
	} else {
		res.ByURI = make(map[string]json.RawMessage, len(byURI))
		for u, d := range byURI {
			res.ByURI[u] = append(json.RawMessage(nil), d...)
		}
	}
	s.lsp.mu.Unlock()
	return res, nil
}

func (s *edgeServer) handleLSPStatus(_ context.Context, _ json.RawMessage) (any, error) {
	snaps := s.lsp.mgr.ActiveServers()
	servers := make([]rpcv1.LSPServerStatus, 0, len(snaps))
	for _, snap := range snaps {
		servers = append(servers, rpcv1.LSPServerStatus{
			Language:    snap.Key.Language,
			WorkspaceID: string(snap.Key.WorkspaceID),
			HostKind:    string(snap.Host.Kind),
			HostID:      string(snap.Host.ID),
			Distro:      snap.Host.Distro,
			RefCount:    snap.RefCount,
			Starting:    snap.Starting,
		})
	}
	return rpcv1.LSPStatusResult{
		ActiveCount: len(servers),
		Servers:     servers,
	}, nil
}

func (s *edgeServer) handleLSPShutdown(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.LSPShutdownParams
	if err := decodeOptionalEdgeParams(raw, &params); err != nil {
		return nil, err
	}
	stopped := 0
	if params.All || (strings.TrimSpace(params.Language) == "" && strings.TrimSpace(params.WorkspaceID) == "") {
		snaps := s.lsp.mgr.ActiveServers()
		for _, snap := range snaps {
			s.lsp.dropServerState(snap.Key)
			if s.lsp.mgr.ShutdownServer(ctx, snap.Key.Language, snap.Key.WorkspaceID) {
				stopped++
			}
		}
		return rpcv1.LSPShutdownResult{OK: true, Stopped: stopped}, nil
	}
	lang := wslsp.NormalizeLanguage(params.Language)
	wsID := workspace.WorkspaceID(strings.TrimSpace(params.WorkspaceID))
	if wsID == "" {
		wsID = "default"
	}
	key := wslsp.ServerKey{Language: lang, WorkspaceID: wsID}
	s.lsp.dropServerState(key)
	if s.lsp.mgr.ShutdownServer(ctx, lang, wsID) {
		stopped = 1
	}
	return rpcv1.LSPShutdownResult{OK: true, Stopped: stopped}, nil
}

func (h *edgeLSPHost) dropServerState(key wslsp.ServerKey) {
	h.mu.Lock()
	delete(h.sessions, key)
	delete(h.diagnostics, key)
	for id, l := range h.leases {
		if l.key == key {
			delete(h.leases, id)
		}
	}
	h.mu.Unlock()
}

func (s *edgeServer) handleLSPAnnotate(_ context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.LSPAnnotateParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidEdgeParamsErr(err)
	}
	wsID := workspace.WorkspaceID(strings.TrimSpace(params.WorkspaceID))
	var caps []wslsp.LanguageCapability
	if len(params.EntryNames) > 0 {
		caps = s.lsp.mgr.AnnotateWorkspaceFromNames(wsID, params.EntryNames)
	} else {
		caps = s.lsp.mgr.AnnotateWorkspace(wsID, params.RootDir)
	}
	return rpcv1.LSPCapabilitiesResult{Capabilities: toRPCCapabilities(caps)}, nil
}

func (s *edgeServer) handleLSPCapabilities(_ context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		WorkspaceID string `json:"workspace_id"`
	}
	if err := decodeOptionalEdgeParams(raw, &params); err != nil {
		return nil, err
	}
	caps := s.lsp.mgr.Capabilities(workspace.WorkspaceID(strings.TrimSpace(params.WorkspaceID)))
	return rpcv1.LSPCapabilitiesResult{Capabilities: toRPCCapabilities(caps)}, nil
}

func toRPCCapabilities(in []wslsp.LanguageCapability) []rpcv1.LSPCapability {
	out := make([]rpcv1.LSPCapability, 0, len(in))
	for _, c := range in {
		out = append(out, rpcv1.LSPCapability{
			Language:   c.Language,
			ServerName: c.ServerName,
			Markers:    append([]string(nil), c.Markers...),
			Available:  c.Available,
			Active:     c.Active,
		})
	}
	return out
}

func mapLSPError(err error) error {
	if err == nil {
		return nil
	}
	var rpcErr *rpcv1.Error
	if errors.As(err, &rpcErr) {
		return rpcErr
	}
	var lspErr *wslsp.RPCError
	if errors.As(err, &lspErr) {
		return &rpcv1.Error{Code: lspErr.Code, Message: lspErr.Message, Data: lspErr.Data}
	}
	switch {
	case errors.Is(err, wslsp.ErrInvalidLanguage),
		errors.Is(err, wslsp.ErrInvalidWorkspace),
		errors.Is(err, wslsp.ErrInvalidServerSpec):
		return &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	case errors.Is(err, wslsp.ErrUnsupportedLanguage):
		return &rpcv1.Error{Code: rpcv1.CodeUnsupportedCapability, Message: err.Error()}
	case errors.Is(err, wslsp.ErrManagerClosed):
		return &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: err.Error()}
	default:
		return &rpcv1.Error{Code: rpcv1.CodeInternalError, Message: fmt.Sprintf("lsp: %v", err)}
	}
}
